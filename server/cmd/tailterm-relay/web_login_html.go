package main

const webLoginPageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
<title>iFlyTerm 远程网页登录</title>
<script>
(function(){
  var t = '';
  try { t = localStorage.getItem('ifly_theme') || ''; } catch (e) {}
  if (t !== 'light' && t !== 'dark') t = (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches) ? 'dark' : 'light';
  document.documentElement.dataset.theme = t;
})();
</script>
<style>
  :root, [data-theme="light"] {
    --bg-page: #f1f5f9;
    --bg-card: #ffffff;
    --bg-soft: #f8fafc;
    --border-subtle: #e2e8f0;
    --text-primary: #0f172a;
    --text-secondary: #475569;
    --text-muted: #64748b;
    --accent-blue: #2563eb;
    --accent-blue-text: #1d4ed8;
    --accent-blue-bg: rgba(37, 99, 235, 0.08);
    --accent-blue-border: rgba(37, 99, 235, 0.24);
    --status-green-text: #166534;
    --status-green-bg: rgba(22, 163, 74, 0.10);
    --status-green-border: rgba(22, 163, 74, 0.28);
    --status-amber: #d97706;
    --status-amber-text: #92400e;
    --status-amber-bg: rgba(217, 119, 6, 0.12);
    --status-amber-border: rgba(217, 119, 6, 0.28);
    --status-red-text: #b91c1c;
    --status-red-bg: rgba(220, 38, 38, 0.10);
    --status-red-border: rgba(220, 38, 38, 0.28);
    --btn-primary-bg: #2563eb;
    --btn-primary-fg: #ffffff;
    --skeleton-bg: #e2e8f0;
    --shadow-card: 0 18px 44px rgba(15, 23, 42, 0.08);
    --qr-border: #e2e8f0;
  }
  [data-theme="dark"] {
    --bg-page: #0b1120;
    --bg-card: #131c31;
    --bg-soft: #1a243b;
    --border-subtle: #24324a;
    --text-primary: #f0f4f8;
    --text-secondary: #cbd5e1;
    --text-muted: #94a3b8;
    --accent-blue: #3b82f6;
    --accent-blue-text: #60a5fa;
    --accent-blue-bg: rgba(59, 130, 246, 0.16);
    --accent-blue-border: rgba(96, 165, 250, 0.34);
    --status-green-text: #4ade80;
    --status-green-bg: rgba(34, 197, 94, 0.16);
    --status-green-border: rgba(74, 222, 128, 0.30);
    --status-amber: #f59e0b;
    --status-amber-text: #fbbf24;
    --status-amber-bg: rgba(245, 158, 11, 0.16);
    --status-amber-border: rgba(251, 191, 36, 0.30);
    --status-red-text: #f87171;
    --status-red-bg: rgba(239, 68, 68, 0.16);
    --status-red-border: rgba(248, 113, 113, 0.30);
    --btn-primary-bg: #2563eb;
    --btn-primary-fg: #ffffff;
    --skeleton-bg: #1e293b;
    --shadow-card: 0 22px 54px rgba(0, 0, 0, 0.45);
    --qr-border: rgba(148, 163, 184, 0.28);
  }

  * { box-sizing: border-box; margin: 0; padding: 0; }
  body {
    min-height: 100vh;
    min-height: 100dvh;
    display: flex;
    flex-direction: column;
    align-items: center;
    padding: 24px 16px;
    background: var(--bg-page);
    color: var(--text-primary);
    font-family: "Segoe UI", "Microsoft YaHei", "PingFang SC", system-ui, -apple-system, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .page-wrap {
    width: 100%;
    margin: auto 0;
    display: flex;
    flex-direction: column;
    align-items: center;
  }

  :focus-visible {
    outline: 2px solid var(--accent-blue-text);
    outline-offset: 2px;
  }

  .reason-banner {
    width: 100%;
    max-width: 440px;
    margin-bottom: 12px;
    padding: 10px 14px;
    border-radius: 12px;
    font-size: 13px;
    line-height: 1.45;
    display: none;
    border: 1px solid var(--border-subtle);
  }
  .reason-banner.show { display: block; }
  .reason-banner.ok {
    color: var(--status-green-text);
    background: var(--status-green-bg);
    border-color: var(--status-green-border);
  }
  .reason-banner.warn {
    color: var(--status-amber-text);
    background: var(--status-amber-bg);
    border-color: var(--status-amber-border);
  }

  .card {
    width: 100%;
    max-width: 440px;
    background: var(--bg-card);
    border: 1px solid var(--border-subtle);
    border-radius: 18px;
    padding: 24px;
    box-shadow: var(--shadow-card);
  }

  .card-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 18px;
  }
  .brand-wrap {
    min-width: 0;
    flex: 1;
  }
  .brand-row {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-bottom: 8px;
  }
  .brand-icon {
    width: 24px;
    height: 24px;
    flex-shrink: 0;
    color: var(--accent-blue-text);
  }
  .brand-title {
    font-size: 18px;
    font-weight: 700;
    line-height: 1.25;
    letter-spacing: -0.01em;
  }

  .gw-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    max-width: 100%;
    padding: 4px 10px;
    border-radius: 999px;
    font-size: 12px;
    font-weight: 600;
    border: 1px solid transparent;
  }
  .gw-pill svg { width: 13px; height: 13px; flex-shrink: 0; }
  .gw-pill-text {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .gw-pill.official {
    color: var(--status-green-text);
    background: var(--status-green-bg);
    border-color: var(--status-green-border);
  }
  .gw-pill.custom {
    color: var(--accent-blue-text);
    background: var(--accent-blue-bg);
    border-color: var(--accent-blue-border);
  }

  .theme-btn {
    width: 40px;
    height: 40px;
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    background: var(--bg-soft);
    color: var(--text-secondary);
    border: 1px solid var(--border-subtle);
    border-radius: 10px;
    cursor: pointer;
  }
  .theme-btn:hover { color: var(--text-primary); border-color: var(--accent-blue-border); }
  .theme-btn svg { width: 18px; height: 18px; }

  .card-body {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .qr-col {
    display: flex;
    justify-content: center;
  }

  /* QR frame ALWAYS keeps pure white background + pure black modules + 12px quiet zone */
  .qr-frame {
    position: relative;
    width: 212px;
    height: 212px;
    padding: 12px;
    border-radius: 14px;
    background: #ffffff;
    border: 1px solid var(--qr-border);
    box-shadow: 0 6px 18px rgba(15, 23, 42, 0.08);
    display: flex;
    align-items: center;
    justify-content: center;
    overflow: hidden;
  }
  .qr-frame canvas {
    width: 188px;
    height: 188px;
    display: block;
    image-rendering: pixelated;
    transition: opacity 0.2s ease;
  }
  .qr-frame.is-loading canvas { opacity: 0; }
  .qr-frame.is-scanned canvas { opacity: 0.18; }
  .qr-frame.is-dim canvas { opacity: 0.16; }

  .qr-skeleton {
    position: absolute;
    inset: 12px;
    border-radius: 8px;
    background: var(--skeleton-bg);
    display: none;
    animation: pulse 1.3s ease-in-out infinite;
  }
  .qr-frame.is-loading .qr-skeleton { display: block; }

  .qr-overlay {
    position: absolute;
    inset: 0;
    display: none;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    padding: 16px;
    text-align: center;
    background: rgba(255, 255, 255, 0.84);
    backdrop-filter: blur(2px);
  }
  .qr-overlay.show { display: flex; }
  .qr-overlay.scanned-mask { background: rgba(255, 255, 255, 0.72); }

  .overlay-badge {
    width: 44px;
    height: 44px;
    border-radius: 999px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  .overlay-badge.green { background: #16a34a; color: #ffffff; }
  .overlay-badge.amber { background: #d97706; color: #ffffff; }
  .overlay-badge.red { background: #dc2626; color: #ffffff; }
  .overlay-badge svg { width: 24px; height: 24px; }
  .overlay-text {
    font-size: 13.5px;
    font-weight: 700;
    color: #0f172a;
    line-height: 1.35;
  }

  .info-col {
    display: flex;
    flex-direction: column;
    gap: 12px;
    min-width: 0;
  }

  /* 2-digit confirm code bar — NEVER obscured in scanned state */
  .code-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 12px 16px;
    border-radius: 12px;
    background: var(--accent-blue-bg);
    border: 1.5px solid var(--accent-blue-border);
    transition: box-shadow 0.25s ease, border-color 0.25s ease;
  }
  .code-bar.is-focus {
    border-color: var(--accent-blue);
    box-shadow: 0 0 0 3px var(--accent-blue-bg);
    animation: codePulse 1.8s ease-in-out infinite;
  }
  .code-bar.is-muted {
    background: var(--bg-soft);
    border-color: var(--border-subtle);
    animation: none;
    box-shadow: none;
  }
  .code-labels { min-width: 0; }
  .code-title {
    font-size: 12.5px;
    font-weight: 600;
    color: var(--text-primary);
    margin-bottom: 2px;
  }
  .code-sub {
    font-size: 11.5px;
    color: var(--text-secondary);
    line-height: 1.35;
  }
  .code-digits {
    font-family: "Cascadia Mono", Consolas, ui-monospace, monospace;
    font-size: 36px;
    font-weight: 800;
    line-height: 1;
    letter-spacing: 0.14em;
    font-variant-numeric: tabular-nums;
    color: var(--accent-blue-text);
    flex-shrink: 0;
    padding-left: 4px;
  }
  .code-digits.is-word {
    font-family: inherit;
    font-size: 16px;
    font-weight: 700;
    letter-spacing: 0.02em;
    color: var(--status-green-text);
  }
  .code-bar.is-muted .code-digits { color: var(--text-muted); }
  .code-bar.is-muted .code-digits.is-word { color: var(--status-green-text); }

  .timer-block {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .progress-track {
    width: 100%;
    height: 4px;
    border-radius: 999px;
    background: var(--border-subtle);
    overflow: hidden;
  }
  .progress-fill {
    height: 100%;
    width: 100%;
    border-radius: 999px;
    background: var(--accent-blue);
    transform-origin: left center;
    transition: width 0.25s linear, background-color 0.2s ease;
  }
  .progress-fill.warn { background: var(--status-amber); }

  .timer-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    font-size: 12.5px;
    color: var(--text-secondary);
  }
  .timer-val { font-variant-numeric: tabular-nums; }
  .timer-val.warn { color: var(--status-amber-text); font-weight: 600; }

  .status-box {
    padding: 10px 12px;
    border-radius: 10px;
    font-size: 13px;
    line-height: 1.45;
    color: var(--text-secondary);
    background: var(--bg-soft);
    border: 1px solid var(--border-subtle);
  }
  .status-box.ok {
    color: var(--status-green-text);
    background: var(--status-green-bg);
    border-color: var(--status-green-border);
    font-weight: 600;
  }
  .status-box.warn {
    color: var(--status-amber-text);
    background: var(--status-amber-bg);
    border-color: var(--status-amber-border);
    font-weight: 600;
  }
  .status-box.err {
    color: var(--status-red-text);
    background: var(--status-red-bg);
    border-color: var(--status-red-border);
    font-weight: 600;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    min-height: 36px;
    padding: 0 14px;
    border-radius: 8px;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    border: 1px solid transparent;
    transition: opacity 0.15s ease, border-color 0.15s ease;
  }
  .btn:disabled { opacity: 0.52; cursor: not-allowed; }
  .btn-primary {
    background: var(--btn-primary-bg);
    color: var(--btn-primary-fg);
  }
  .btn-primary:hover:not(:disabled) { opacity: 0.92; }
  .btn-ghost {
    background: var(--bg-soft);
    color: var(--text-primary);
    border-color: var(--border-subtle);
  }
  .btn-ghost:hover:not(:disabled) { border-color: var(--accent-blue-border); color: var(--accent-blue-text); }

  .card-footer {
    margin-top: 16px;
    padding-top: 12px;
    border-top: 1px solid var(--border-subtle);
    font-size: 12px;
    line-height: 1.5;
    color: var(--text-muted);
    text-align: center;
  }
  .custom-hint {
    margin-top: 4px;
    color: var(--accent-blue-text);
    display: none;
  }
  .custom-hint.show { display: block; }

  @keyframes pulse {
    0%, 100% { opacity: 0.55; }
    50% { opacity: 1; }
  }
  @keyframes codePulse {
    0%, 100% { box-shadow: 0 0 0 2px var(--accent-blue-bg); }
    50% { box-shadow: 0 0 0 6px var(--accent-blue-bg); }
  }

  @media (prefers-reduced-motion: reduce) {
    .qr-skeleton, .code-bar.is-focus { animation: none; }
    .progress-fill { transition: none; }
  }

  /* Touch & <=767px 44px minimum target size */
  @media (max-width: 767px), (pointer: coarse) {
    .theme-btn { width: 44px; height: 44px; }
    .btn { min-height: 44px; }
  }

  /* Mobile portrait */
  @media (max-width: 599px) {
    body { padding: 16px 12px calc(16px + env(safe-area-inset-bottom)); }
    .card { padding: 18px 16px; }
    .qr-frame { width: min(56vw, 200px); height: min(56vw, 200px); }
    .qr-frame canvas { width: 100%; height: 100%; }
  }

  /* Mobile / short-window landscape: auto 2-column layout so QR & confirm code fit on one screen */
  @media (max-height: 520px) and (min-width: 520px) {
    body { padding: 10px 16px; }
    .reason-banner { max-width: 660px; margin-bottom: 8px; padding: 8px 12px; }
    .card { max-width: 660px; padding: 16px 20px; }
    .card-header { margin-bottom: 12px; }
    .card-body {
      display: grid;
      grid-template-columns: 184px 1fr;
      gap: 20px;
      align-items: center;
    }
    .qr-frame { width: 172px; height: 172px; padding: 12px; }
    .qr-frame canvas { width: 148px; height: 148px; }
    .qr-overlay { padding: 10px; gap: 6px; }
    .overlay-badge { width: 32px; height: 32px; }
    .overlay-badge svg { width: 18px; height: 18px; }
    .overlay-text { font-size: 12.5px; }
    .card-footer { margin-top: 10px; padding-top: 8px; }
  }
</style>
</head>
<body>
  <div class="page-wrap">
  <div class="reason-banner" id="reasonBanner" role="status"></div>

  <main class="card">
    <header class="card-header">
      <div class="brand-wrap">
        <div class="brand-row">
          <svg class="brand-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <rect x="3" y="4" width="18" height="14" rx="2.5"></rect>
            <polyline points="7 9 10 11.5 7 14"></polyline>
            <line x1="12.5" y1="14" x2="16.5" y2="14"></line>
            <line x1="8" y1="21" x2="16" y2="21"></line>
          </svg>
          <h1 class="brand-title">iFlyTerm 远程网页登录</h1>
        </div>
        <div class="gw-pill official" id="gwPill" title="">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M12 2l7 4v6c0 5-3.5 8.5-7 10-3.5-1.5-7-5-7-10V6l7-4z"></path>
            <polyline points="9 12 11.2 14.2 15.5 9.8"></polyline>
          </svg>
          <span class="gw-pill-text" id="gwPillText">中转网关</span>
        </div>
      </div>
      <button class="theme-btn" id="btnTheme" type="button" aria-label="切换深浅主题" title="切换深浅主题">
        <svg id="themeIcon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"></svg>
      </button>
    </header>

    <section class="card-body">
      <div class="qr-col">
        <div class="qr-frame is-loading" id="qrFrame">
          <div class="qr-skeleton" aria-hidden="true"></div>
          <canvas id="qrCanvas" width="188" height="188" aria-label="一次性登录二维码"></canvas>
          <div class="qr-overlay" id="qrOverlay">
            <div class="overlay-badge green" id="overlayBadge"></div>
            <div class="overlay-text" id="overlayMsg">二维码已失效</div>
            <button class="btn btn-primary" id="btnOverlayAction" type="button">点击刷新二维码</button>
          </div>
        </div>
      </div>

      <div class="info-col">
        <div class="code-bar is-muted" id="codeBar">
          <div class="code-labels">
            <div class="code-title">手机确认核对码</div>
            <div class="code-sub">请与手机上 3 选 1 按钮核对一致</div>
          </div>
          <div class="code-digits" id="confirmCode">--</div>
        </div>

        <div class="timer-block">
          <div class="progress-track" aria-hidden="true">
            <div class="progress-fill" id="progressFill"></div>
          </div>
          <div class="timer-row">
            <span class="timer-val" id="timerText">有效期剩余 --:--</span>
            <button class="btn btn-ghost" id="btnRefresh" type="button">刷新</button>
          </div>
        </div>

        <div class="status-box" id="statusBox" role="status" aria-live="polite">
          正在生成一次性登录二维码...
        </div>
      </div>
    </section>

    <footer class="card-footer">
      <div>仅需手机已配对办公室电脑 · 临时模式关闭浏览器即失效</div>
      <div class="custom-hint" id="customGwHint">自建中转需在手机端该主机设置中关联此域名方可扫码</div>
    </footer>
  </main>
  </div>

<script>
(function(){
  const $ = id => document.getElementById(id);

  // 1. Theme toggle & system sync
  const SUN_SVG = '<circle cx="12" cy="12" r="4"></circle><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41"></path>';
  const MOON_SVG = '<path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"></path>';
  function syncThemeIcon() {
    const isDark = document.documentElement.dataset.theme === 'dark';
    $('themeIcon').innerHTML = isDark ? SUN_SVG : MOON_SVG;
  }
  syncThemeIcon();
  $('btnTheme').addEventListener('click', () => {
    const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = next;
    try { localStorage.setItem('ifly_theme', next); } catch (_) {}
    syncThemeIcon();
  });
  if (window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const onSysChange = e => {
      let saved = '';
      try { saved = localStorage.getItem('ifly_theme') || ''; } catch (_) {}
      if (saved !== 'light' && saved !== 'dark') {
        document.documentElement.dataset.theme = e.matches ? 'dark' : 'light';
        syncThemeIcon();
      }
    };
    if (mq.addEventListener) mq.addEventListener('change', onSysChange);
  }

  // 2. Gateway identity pill (official vs custom self-hosted)
  const host = (window.location.hostname || '').toLowerCase();
  const gwPill = $('gwPill');
  const gwPillText = $('gwPillText');
  if (host === 'app.ifly.qzz.io') {
    gwPill.className = 'gw-pill official';
    gwPillText.textContent = '官方中转网关 · ' + host;
    gwPill.title = '官方中转网关 · ' + host;
  } else {
    gwPill.className = 'gw-pill custom';
    gwPillText.textContent = '自建中转网关 · ' + (host || window.location.host || 'localhost');
    gwPill.title = gwPillText.textContent;
    $('customGwHint').classList.add('show');
  }

  // 3. Re-login reason banner (?reason=logged_out|expired|idle)
  const reason = new URLSearchParams(window.location.search).get('reason');
  const banner = $('reasonBanner');
  if (reason === 'logged_out') {
    banner.textContent = '已安全退出登录，本机缓存与登录态已清理。';
    banner.className = 'reason-banner show ok';
  } else if (reason === 'expired') {
    banner.textContent = '网页登录会话已过期或已在手机/电脑端下线，请重新扫码。';
    banner.className = 'reason-banner show warn';
  } else if (reason === 'idle') {
    banner.textContent = '因长时间无操作已自动安全登出，请重新扫码。';
    banner.className = 'reason-banner show warn';
  }

  // 4. Zero-dependency QR Code generator (Byte mode, Level L, Version 1-10)
  const GF_EXP = new Uint8Array(512), GF_LOG = new Uint8Array(256);
  let gx = 1;
  for (let i = 0; i < 255; i++) { GF_EXP[i] = gx; GF_LOG[gx] = i; gx <<= 1; if (gx & 256) gx ^= 285; }
  for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];
  const gfMul = (a, b) => (a && b) ? GF_EXP[GF_LOG[a] + GF_LOG[b]] : 0;
  function rsGen(deg) {
    let p = [1];
    for (let i = 0; i < deg; i++) {
      const q = new Array(p.length + 1).fill(0);
      for (let j = 0; j < p.length; j++) {
        q[j] ^= p[j];
        q[j + 1] ^= gfMul(p[j], GF_EXP[i]);
      }
      p = q;
    }
    return p;
  }
  function rsEncode(data, ecLen) {
    const gen = rsGen(ecLen);
    const out = new Uint8Array(data.length + ecLen);
    out.set(data);
    for (let i = 0; i < data.length; i++) {
      const f = out[i];
      if (!f) continue;
      for (let j = 0; j < gen.length; j++) out[i + j] ^= gfMul(gen[j], f);
    }
    return out.slice(data.length);
  }
  const SPECS = [
    [1,19,7,1,19,0,0,[]],
    [2,34,10,1,34,0,0,[6,18]],
    [3,55,15,1,55,0,0,[6,22]],
    [4,80,20,1,80,0,0,[6,26]],
    [5,108,26,1,108,0,0,[6,30]],
    [6,136,18,2,68,0,0,[6,34]],
    [7,156,20,2,78,0,0,[6,22,38]],
    [8,194,24,2,97,0,0,[6,24,42]],
    [9,232,30,2,116,0,0,[6,26,46]],
    [10,274,18,2,68,2,69,[6,28,50]]
  ];
  const VER_INFO = {7:0x07C94,8:0x085BC,9:0x09A99,10:0x0A4D3};

  function encodeQR(text) {
    const bytes = new TextEncoder().encode(text);
    let spec = null;
    for (const s of SPECS) {
      const cap = s[1] - (s[0] >= 10 ? 3 : 2);
      if (bytes.length <= cap) { spec = s; break; }
    }
    if (!spec) throw new Error('QR payload too long');
    const [ver, totalData, ecLen, b1, c1, b2, c2, aligns] = spec;
    const size = ver * 4 + 17;

    const bits = [];
    const pushBits = (val, len) => { for (let i = len - 1; i >= 0; i--) bits.push((val >> i) & 1); };
    pushBits(0x4, 4);
    pushBits(bytes.length, ver >= 10 ? 16 : 8);
    for (const b of bytes) pushBits(b, 8);
    const maxBits = totalData * 8;
    for (let i = 0; i < 4 && bits.length < maxBits; i++) bits.push(0);
    while (bits.length % 8) bits.push(0);
    const data = [];
    for (let i = 0; i < bits.length; i += 8) {
      let v = 0;
      for (let j = 0; j < 8; j++) v = (v << 1) | bits[i + j];
      data.push(v);
    }
    let padToggle = 0;
    while (data.length < totalData) data.push((padToggle++ & 1) ? 0x11 : 0xEC);

    const blocks = [], ecs = [];
    let pos = 0;
    for (let i = 0; i < b1; i++) { const bl = data.slice(pos, pos + c1); pos += c1; blocks.push(bl); ecs.push(rsEncode(bl, ecLen)); }
    for (let i = 0; i < b2; i++) { const bl = data.slice(pos, pos + c2); pos += c2; blocks.push(bl); ecs.push(rsEncode(bl, ecLen)); }
    const stream = [];
    const maxCW = Math.max(c1, c2);
    for (let i = 0; i < maxCW; i++) for (const bl of blocks) if (i < bl.length) stream.push(bl[i]);
    for (let i = 0; i < ecLen; i++) for (const ec of ecs) stream.push(ec[i]);

    const mat = Array.from({length: size}, () => new Int8Array(size).fill(-1));
    const func = Array.from({length: size}, () => new Uint8Array(size));
    const setMod = (r, c, v, isFunc) => {
      if (r < 0 || c < 0 || r >= size || c >= size) return;
      mat[r][c] = v ? 1 : 0;
      if (isFunc) func[r][c] = 1;
    };
    const drawFinder = (r0, c0) => {
      for (let r = -1; r <= 7; r++) for (let c = -1; c <= 7; c++) {
        const rr = r0 + r, cc = c0 + c;
        if (rr < 0 || cc < 0 || rr >= size || cc >= size) continue;
        const on = (r >= 0 && r <= 6 && c >= 0 && c <= 6) &&
          (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
        setMod(rr, cc, on, true);
      }
    };
    drawFinder(0, 0); drawFinder(0, size - 7); drawFinder(size - 7, 0);
    // Draw Alignment Patterns BEFORE Timing Patterns so (6, 24) / (24, 6) etc. in V7-V10 are not skipped!
    for (const r of aligns) for (const c of aligns) {
      if (func[r][c]) continue;
      for (let dr = -2; dr <= 2; dr++) for (let dc = -2; dc <= 2; dc++) {
        setMod(r + dr, c + dc, Math.max(Math.abs(dr), Math.abs(dc)) !== 1, true);
      }
    }
    for (let i = 8; i < size - 8; i++) {
      if (!func[6][i]) setMod(6, i, (i & 1) === 0, true);
      if (!func[i][6]) setMod(i, 6, (i & 1) === 0, true);
    }
    setMod(size - 8, 8, 1, true);
    for (let i = 0; i < 9; i++) { if (!func[8][i]) setMod(8, i, 0, true); if (!func[i][8]) setMod(i, 8, 0, true); }
    for (let i = 0; i < 8; i++) { setMod(8, size - 1 - i, 0, true); setMod(size - 1 - i, 8, 0, true); }
    if (VER_INFO[ver]) {
      const vi = VER_INFO[ver];
      for (let i = 0; i < 18; i++) {
        const bit = (vi >> i) & 1;
        const a = Math.floor(i / 3), b = size - 11 + (i % 3);
        setMod(a, b, bit, true); setMod(b, a, bit, true);
      }
    }
    const allBits = [];
    for (const cw of stream) for (let i = 7; i >= 0; i--) allBits.push((cw >> i) & 1);
    let bi = 0, dir = -1;
    for (let col = size - 1; col > 0; col -= 2) {
      if (col === 6) col--;
      for (let step = 0; step < size; step++) {
        const r = dir === -1 ? (size - 1 - step) : step;
        for (let dx = 0; dx < 2; dx++) {
          const c = col - dx;
          if (func[r][c]) continue;
          let bit = bi < allBits.length ? allBits[bi++] : 0;
          if (((r + c) & 1) === 0) bit ^= 1;
          mat[r][c] = bit;
        }
      }
      dir = -dir;
    }
    const fmt = 0x77C4;
    for (let i = 0; i < 15; i++) {
      const bit = (fmt >> i) & 1;
      if (i < 6) setMod(i, 8, bit, true);
      else if (i < 8) setMod(i + 1, 8, bit, true);
      else setMod(size - 15 + i, 8, bit, true);
      if (i < 8) setMod(8, size - 1 - i, bit, true);
      else if (i < 9) setMod(8, 15 - i, bit, true);
      else setMod(8, 14 - i, bit, true);
    }
    return mat;
  }

  function renderQR(canvas, text) {
    const mat = encodeQR(text);
    const n = mat.length;
    const scale = Math.max(2, Math.floor(canvas.width / n));
    const drawSize = n * scale;
    const offset = Math.floor((canvas.width - drawSize) / 2);
    const ctx = canvas.getContext('2d');
    ctx.fillStyle = '#ffffff';
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.fillStyle = '#0f172a';
    for (let r = 0; r < n; r++) {
      for (let c = 0; c < n; c++) {
        if (mat[r][c] === 1) {
          ctx.fillRect(offset + c * scale, offset + r * scale, scale, scale);
        }
      }
    }
  }

  // 5. 7-state login controller
  const ICON_CHECK = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"></polyline></svg>';
  const ICON_WARN = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"></circle><line x1="12" y1="8" x2="12" y2="12"></line><line x1="12" y1="16" x2="12.01" y2="16"></line></svg>';
  const ICON_ERR = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"><line x1="18" y1="6" x2="6" y2="18"></line><line x1="6" y1="6" x2="18" y2="18"></line></svg>';

  let es = null, countdownTimer = null, cooldownTimer = null;
  let currentLID = '', currentCode = '';
  let refreshBlockedUntil = 0;

  function fmtMMSS(sec) {
    sec = Math.max(0, Math.ceil(sec));
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return String(m).padStart(2, '0') + ':' + String(s).padStart(2, '0');
  }

  function setStatus(text, tone) {
    const el = $('statusBox');
    el.textContent = text;
    el.className = 'status-box' + (tone ? ' ' + tone : '');
  }

  function setOverlay(opts) {
    const ov = $('qrOverlay');
    const frame = $('qrFrame');
    if (!opts) {
      ov.className = 'qr-overlay';
      frame.classList.remove('is-scanned', 'is-dim');
      return;
    }
    ov.className = 'qr-overlay show' + (opts.scanned ? ' scanned-mask' : '');
    frame.classList.toggle('is-scanned', !!opts.scanned);
    frame.classList.toggle('is-dim', !opts.scanned);
    const badge = $('overlayBadge');
    badge.className = 'overlay-badge ' + (opts.tone || 'amber');
    badge.innerHTML = opts.icon || ICON_WARN;
    $('overlayMsg').textContent = opts.msg || '';
    const btn = $('btnOverlayAction');
    if (opts.btnText) {
      btn.style.display = '';
      btn.textContent = opts.btnText;
      btn.disabled = !!opts.btnDisabled;
    } else {
      btn.style.display = 'none';
    }
  }

  function cleanupStreams() {
    if (es) { es.close(); es = null; }
    if (countdownTimer) { clearInterval(countdownTimer); countdownTimer = null; }
  }

  function applyRefreshCooldown(ms) {
    refreshBlockedUntil = Date.now() + ms;
    const btn = $('btnRefresh');
    btn.disabled = true;
    setTimeout(() => {
      if (Date.now() >= refreshBlockedUntil && !cooldownTimer) {
        btn.disabled = false;
      }
    }, ms + 20);
  }

  function clearRefreshCooldown() {
    refreshBlockedUntil = 0;
    if (!cooldownTimer) $('btnRefresh').disabled = false;
  }

  function startRateLimitCooldown(sec, isBusy) {
    if (cooldownTimer) clearInterval(cooldownTimer);
    let left = Math.max(5, Math.min(120, Math.ceil(Number(sec) || 15)));
    const btn = $('btnRefresh');
    const ovBtn = $('btnOverlayAction');
    const prefix = isBusy ? '服务繁忙，请 ' : '刷新过于频繁，请 ';
    const tick = () => {
      if (left <= 0) {
        clearInterval(cooldownTimer);
        cooldownTimer = null;
        refreshBlockedUntil = 0;
        btn.disabled = false;
        ovBtn.disabled = false;
        ovBtn.textContent = '刷新二维码';
        setStatus('请点击刷新重新生成登录二维码', 'warn');
        return;
      }
      btn.disabled = true;
      ovBtn.disabled = true;
      ovBtn.textContent = left + 's 后重试';
      setStatus(prefix + left + 's 后重试', 'warn');
      left--;
    };
    tick();
    cooldownTimer = setInterval(tick, 1000);
  }

  async function doExchange(lid) {
    $('btnRefresh').disabled = true;
    setStatus('授权成功，正在安全接入目标电脑...', 'ok');
    $('codeBar').className = 'code-bar is-muted';
    $('confirmCode').className = 'code-digits is-word';
    $('confirmCode').textContent = '已验证';
    setOverlay({ scanned: true, tone: 'green', icon: ICON_CHECK, msg: '验证通过，正在接入...' });
    try {
      const resp = await fetch('/_web/api/login/exchange', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ lid })
      });
      if (!resp.ok) {
        setStatus('登录确认失败，请刷新二维码重试', 'err');
        $('confirmCode').className = 'code-digits';
        $('confirmCode').textContent = '--';
        clearRefreshCooldown();
        setOverlay({ tone: 'red', icon: ICON_ERR, msg: '登录确认失败', btnText: '刷新二维码' });
        return;
      }
      window.location.replace('/');
    } catch (_) {
      setStatus('网络连接中断，恢复后点击重试', 'err');
      $('confirmCode').className = 'code-digits';
      $('confirmCode').textContent = '--';
      clearRefreshCooldown();
      setOverlay({ tone: 'red', icon: ICON_ERR, msg: '网络连接中断', btnText: '重试' });
    }
  }

  async function startLogin() {
    if (cooldownTimer || Date.now() < refreshBlockedUntil) return;
    applyRefreshCooldown(1500);
    cleanupStreams();
    currentLID = '';
    currentCode = '';

    // State 1: loading
    $('qrFrame').className = 'qr-frame is-loading';
    setOverlay(null);
    $('codeBar').className = 'code-bar is-muted';
    $('confirmCode').className = 'code-digits';
    $('confirmCode').textContent = '--';
    $('progressFill').style.width = '100%';
    $('progressFill').classList.remove('warn');
    $('timerText').textContent = '有效期剩余 --:--';
    $('timerText').classList.remove('warn');
    setStatus('正在生成一次性登录二维码...', '');

    try {
      const resp = await fetch('/_web/api/login/init', {
        method: 'POST',
        credentials: 'same-origin'
      });
      let data = {};
      try { data = await resp.json(); } catch (_) {}

      if (resp.status === 429) {
        const raRaw = resp.headers ? resp.headers.get('Retry-After') : '';
        const raNum = parseInt(raRaw || '', 10);
        const waitSec = (Number.isFinite(raNum) && raNum > 0) ? raNum : 15;
        const isBusy = data && data.code === 'busy';
        $('qrFrame').className = 'qr-frame is-dim';
        setOverlay({
          tone: 'amber',
          icon: ICON_WARN,
          msg: isBusy ? '服务繁忙' : '请求过于频繁',
          btnText: waitSec + 's 后重试',
          btnDisabled: true
        });
        startRateLimitCooldown(waitSec, isBusy);
        return;
      }
      if (!resp.ok || !data.ok) {
        clearRefreshCooldown();
        $('qrFrame').className = 'qr-frame is-dim';
        const initErrMap = {
          busy: '服务繁忙，请稍后重试',
          rate_limited: '请求过于频繁，请稍后重试',
          invalid_origin: '页面来源校验未通过，请刷新页面重试',
          invalid_request: '请求参数异常，请刷新重试'
        };
        const initReason = (data && data.code && initErrMap[data.code]) || '服务暂时不可用，请稍后重试';
        setStatus('无法初始化登录：' + initReason, 'err');
        setOverlay({ tone: 'red', icon: ICON_ERR, msg: '初始化失败', btnText: '重试' });
        return;
      }

      // State 2: pending
      currentLID = data.login_id;
      currentCode = data.confirm_code;
      renderQR($('qrCanvas'), data.qr_uri);
      $('qrFrame').className = 'qr-frame';
      $('codeBar').className = 'code-bar';
      $('confirmCode').textContent = currentCode;
      setStatus('打开手机 iFlyTerm → 点击右上角 + 扫一扫', '');

      const totalSec = Math.max(10, Number(data.expires_in || 120));
      const deadline = Date.now() + totalSec * 1000;
      const updateCountdown = () => {
        const remainSec = Math.max(0, (deadline - Date.now()) / 1000);
        const pct = Math.max(0, Math.min(100, (remainSec / totalSec) * 100));
        $('progressFill').style.width = pct.toFixed(2) + '%';
        const isWarn = remainSec <= 20;
        $('progressFill').classList.toggle('warn', isWarn);
        $('timerText').classList.toggle('warn', isWarn);
        $('timerText').textContent = '有效期剩余 ' + fmtMMSS(remainSec);
        if (remainSec <= 0) {
          cleanupStreams();
          $('codeBar').className = 'code-bar is-muted';
          $('confirmCode').textContent = '--';
          setStatus('二维码已过期（一次性有效），点击刷新重新生成', 'warn');
          setOverlay({ tone: 'amber', icon: ICON_WARN, msg: '二维码已过期', btnText: '点击刷新二维码' });
        }
      };
      updateCountdown();
      countdownTimer = setInterval(updateCountdown, 500);

      es = new EventSource('/_web/api/login/events?lid=' + encodeURIComponent(currentLID));
      es.addEventListener('scanned', () => {
        // State 3: scanned — QR dimmed with green check, confirm code stays 100% visible & highlighted!
        setOverlay({ scanned: true, tone: 'green', icon: ICON_CHECK, msg: '手机已扫码' });
        $('codeBar').className = 'code-bar is-focus';
        setStatus('手机已扫码，请在手机端选择核对码 ' + currentCode + ' 确认登录', 'ok');
      });
      es.addEventListener('approved', () => {
        // State 4: approved
        cleanupStreams();
        doExchange(currentLID);
      });
      es.addEventListener('rejected', (e) => {
        // State 6: rejected / invalidated
        cleanupStreams();
        $('codeBar').className = 'code-bar is-muted';
        $('confirmCode').textContent = '--';
        let code = '';
        try { code = (JSON.parse(e.data || '{}').code) || ''; } catch (_) {}
        if (code === 'invalid_confirm_code') {
          setStatus('核对码验证失败，本次二维码已安全作废，请刷新重扫', 'err');
          setOverlay({ tone: 'red', icon: ICON_ERR, msg: '核对码错误，已作废', btnText: '刷新二维码' });
        } else {
          setStatus('已在手机端拒绝此次登录请求', 'err');
          setOverlay({ tone: 'red', icon: ICON_ERR, msg: '已在手机端拒绝', btnText: '刷新二维码' });
        }
      });
      es.addEventListener('expired', () => {
        // State 5: expired
        cleanupStreams();
        $('codeBar').className = 'code-bar is-muted';
        $('confirmCode').textContent = '--';
        setStatus('二维码已过期（一次性有效），点击刷新重新生成', 'warn');
        setOverlay({ tone: 'amber', icon: ICON_WARN, msg: '二维码已过期', btnText: '点击刷新二维码' });
      });
      es.onerror = () => {
        if (es && es.readyState === EventSource.CLOSED) {
          cleanupStreams();
          $('codeBar').className = 'code-bar is-muted';
          $('confirmCode').textContent = '--';
          setStatus('登录通道断开或当前设备打开的登录页过多，请关闭多余标签页后重试', 'warn');
          setOverlay({ tone: 'amber', icon: ICON_WARN, msg: '连接中断', btnText: '重试' });
        }
      };
    } catch (_) {
      clearRefreshCooldown();
      $('qrFrame').className = 'qr-frame is-dim';
      setStatus('网络连接中断，恢复后点击重试', 'err');
      setOverlay({ tone: 'red', icon: ICON_ERR, msg: '网络连接中断', btnText: '重试' });
    }
  }

  $('btnRefresh').addEventListener('click', startLogin);
  $('btnOverlayAction').addEventListener('click', startLogin);
  startLogin();
})();
</script>
</body>
</html>
`
