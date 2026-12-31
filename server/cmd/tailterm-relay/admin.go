package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	adminTokenFile = flag.String("admin-token-file", "", "Path to newline-separated bearer token file (>=16 chars); required when --admin-listen binds a non-loopback address")

	adminActiveTokensMu sync.RWMutex
	adminActiveTokens   []string
)

// isAdminLoopbackAddr reports whether addr is an explicit loopback host:port (127.0.0.1, ::1, localhost).
func isAdminLoopbackAddr(addr string) bool {
	s := strings.TrimSpace(addr)
	if s == "" {
		return false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || strings.TrimSpace(port) == "" || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}

// isPrivateOrLoopbackAdminAddr checks whether addr is strictly loopback, RFC1918 private LAN,
// or Tailscale CGNAT (100.64.0.0/10).
func isPrivateOrLoopbackAdminAddr(addr string) bool {
	s := strings.TrimSpace(addr)
	if s == "" {
		return false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || strings.TrimSpace(port) == "" {
		return false
	}
	if host == "" {
		// Reject wildcard ":18446"
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() {
		// Reject 0.0.0.0 and ::
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	// Tailscale CGNAT 100.64.0.0/10
	if ip.Is4() {
		b := ip.As4()
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return true
		}
	}
	return false
}

// validateAdminListenConfig enforces Fail-Closed startup protection:
// - Public / wildcard / malformed listen addresses are always rejected.
// - Non-loopback private/Tailscale listen addresses REQUIRE a valid --admin-token-file.
// - Loopback listen addresses keep backward compatibility without --admin-token-file,
//   and still enforce Bearer auth if --admin-token-file is explicitly configured.
func validateAdminListenConfig(addr, tokenFilePath string) ([]string, error) {
	if !isPrivateOrLoopbackAdminAddr(addr) {
		return nil, fmt.Errorf("--admin-listen %q must be a loopback, RFC1918 LAN, or Tailscale (100.64.0.0/10) address", addr)
	}
	tf := strings.TrimSpace(tokenFilePath)
	if tf == "" {
		if !isAdminLoopbackAddr(addr) {
			return nil, fmt.Errorf("--admin-listen %q binds a non-loopback address and requires --admin-token-file (fail-closed)", addr)
		}
		return nil, nil
	}
	toks, err := loadTokensFromFile(tf)
	if err != nil {
		return nil, fmt.Errorf("load --admin-token-file %q failed: %w", tf, err)
	}
	if len(toks) == 0 {
		return nil, errors.New("--admin-token-file contains no valid token")
	}
	return toks, nil
}

func setActiveAdminTokens(toks []string) {
	adminActiveTokensMu.Lock()
	if len(toks) == 0 {
		adminActiveTokens = nil
	} else {
		adminActiveTokens = append([]string(nil), toks...)
	}
	adminActiveTokensMu.Unlock()
}

func getActiveAdminTokens() []string {
	adminActiveTokensMu.RLock()
	defer adminActiveTokensMu.RUnlock()
	if len(adminActiveTokens) == 0 {
		return nil
	}
	return append([]string(nil), adminActiveTokens...)
}

// isAllowedAdminListenAddr restricts the admin dashboard strictly to loopback,
// RFC1918 private LAN, or Tailscale CGNAT (100.64.0.0/10) addresses AND fails closed
// when binding a non-loopback address without a valid --admin-token-file.
func isAllowedAdminListenAddr(addr string) bool {
	tf := ""
	if adminTokenFile != nil {
		tf = strings.TrimSpace(*adminTokenFile)
	}
	toks, err := validateAdminListenConfig(addr, tf)
	if err != nil {
		if flag.Parsed() {
			fmt.Fprintf(os.Stderr, "[iflyterm-relay] FATAL: %v\n", err)
		}
		setActiveAdminTokens(nil)
		return false
	}
	setActiveAdminTokens(toks)
	return true
}

type trendPoint struct {
	TS        int64 `json:"ts"`
	Nodes     int   `json:"nodes"`
	Active    int   `json:"active"`
	Bytes     int64 `json:"bytes"`
	DAUNodes  int   `json:"dau_nodes"`
}

type trendSampler struct {
	mu     sync.RWMutex
	points []trendPoint
	maxPts int
	srv    *RelayServer
	cancel context.CancelFunc
	done   chan struct{}
}

func newTrendSampler(srv *RelayServer, interval time.Duration, maxPts int) *trendSampler {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if maxPts <= 0 {
		maxPts = 288 // 24h at 5-minute intervals
	}
	ctx, cancel := context.WithCancel(context.Background())
	ts := &trendSampler{
		points: make([]trendPoint, 0, maxPts),
		maxPts: maxPts,
		srv:    srv,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	ts.recordOnce()
	go func() {
		defer close(ts.done)
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				ts.recordOnce()
			}
		}
	}()
	return ts
}

func (t *trendSampler) recordOnce() {
	snap := t.srv.DashboardSnapshot()
	pt := trendPoint{
		TS:       t.srv.nowFn().Unix(),
		Nodes:    snap.OnlineNodes,
		Active:   snap.ActiveSessions,
		Bytes:    snap.TotalBytesRelayed,
		DAUNodes: snap.DAUNodes,
	}
	t.mu.Lock()
	if len(t.points) >= t.maxPts {
		copy(t.points, t.points[1:])
		t.points[len(t.points)-1] = pt
	} else {
		t.points = append(t.points, pt)
	}
	t.mu.Unlock()
}

func (t *trendSampler) Snapshot() []trendPoint {
	t.mu.RLock()
	out := make([]trendPoint, len(t.points))
	copy(out, t.points)
	t.mu.RUnlock()
	return out
}

func (t *trendSampler) Close() {
	if t == nil {
		return
	}
	t.cancel()
	<-t.done
}

type adminStatsResponse struct {
	RelayDashboardSnapshot
	Trend []trendPoint `json:"trend"`
}

func matchAdminBearerToken(authHeader string, tokens []string) bool {
	raw := strings.TrimSpace(authHeader)
	if len(raw) < len("Bearer ")+1 || !strings.EqualFold(raw[:len("Bearer ")], "Bearer ") {
		return false
	}
	got := strings.TrimSpace(raw[len("Bearer "):])
	if got == "" {
		return false
	}
	for _, want := range tokens {
		if len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

func newAdminHandler(srv *RelayServer, sampler *trendSampler) http.Handler {
	return newAdminHandlerWithTokens(srv, sampler, getActiveAdminTokens())
}

func newAdminHandlerWithTokens(srv *RelayServer, sampler *trendSampler, tokens []string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/api/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		resp := adminStatsResponse{
			RelayDashboardSnapshot: srv.DashboardSnapshot(),
		}
		if sampler != nil {
			resp.Trend = sampler.Snapshot()
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:")
		_, _ = w.Write([]byte(adminDashboardHTML))
	})

	if len(tokens) == 0 {
		return mux
	}
	toksCopy := append([]string(nil), tokens...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !matchAdminBearerToken(r.Header.Get("Authorization"), toksCopy) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="iflyterm-admin"`)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

const adminDashboardHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>iFlyTerm Relay 实时看板</title>
<style>
  :root {
    --bg: #0b1120; --surface: #111827; --card: #162033; --border: #24324a;
    --text: #e2e8f0; --muted: #94a3b8; --blue: #38bdf8; --green: #34d399;
    --amber: #fbbf24; --red: #f87171; --purple: #a78bfa;
  }
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body {
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "Microsoft YaHei", sans-serif;
    background: var(--bg); color: var(--text); line-height: 1.5; padding: 18px;
  }
  .wrap { max-width: 1120px; margin: 0 auto; }
  .topbar {
    display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between;
    gap: 12px; margin-bottom: 18px; padding-bottom: 14px; border-bottom: 1px solid var(--border);
  }
  .title { display: flex; align-items: center; gap: 10px; }
  .dot { width: 10px; height: 10px; border-radius: 50%; background: var(--green); box-shadow: 0 0 10px var(--green); }
  .title h1 { font-size: 19px; font-weight: 700; }
  .sub { font-size: 12px; color: var(--muted); }
  .actions { display: flex; align-items: center; gap: 8px; }
  button {
    background: var(--card); color: var(--text); border: 1px solid var(--border);
    padding: 6px 12px; border-radius: 8px; font-size: 12.5px; cursor: pointer;
  }
  button:hover { border-color: var(--blue); color: var(--blue); }
  .grid {
    display: grid; grid-template-columns: repeat(auto-fit, minmax(175px, 1fr));
    gap: 12px; margin-bottom: 16px;
  }
  .kpi {
    background: var(--card); border: 1px solid var(--border); border-radius: 12px;
    padding: 14px 16px;
  }
  .kpi-label { font-size: 12px; color: var(--muted); margin-bottom: 6px; }
  .kpi-val { font-size: 26px; font-weight: 700; letter-spacing: -0.5px; }
  .kpi-sub { font-size: 11.5px; color: var(--muted); margin-top: 4px; }
  .bar { height: 5px; background: #0f172a; border-radius: 99px; overflow: hidden; margin-top: 8px; }
  .bar > div { height: 100%; border-radius: 99px; transition: width .3s ease; }
  .panel {
    background: var(--card); border: 1px solid var(--border); border-radius: 12px;
    padding: 16px; margin-bottom: 16px;
  }
  .panel-hdr {
    display: flex; align-items: center; justify-content: space-between;
    margin-bottom: 12px; font-size: 14px; font-weight: 600;
  }
  .legend { display: flex; gap: 14px; font-size: 12px; color: var(--muted); }
  .legend span { display: inline-flex; align-items: center; gap: 5px; }
  .swatch { width: 10px; height: 3px; border-radius: 2px; display: inline-block; }
  #chart { width: 100%; height: 170px; display: block; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { text-align: left; padding: 9px 10px; border-bottom: 1px solid var(--border); }
  th { color: var(--muted); font-weight: 500; font-size: 12px; }
  tr:last-child td { border-bottom: none; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
  .pill {
    display: inline-block; padding: 2px 8px; border-radius: 99px; font-size: 11.5px; font-weight: 600;
  }
  .pill-green { background: rgba(52,211,153,.14); color: var(--green); }
  .pill-blue { background: rgba(56,189,248,.14); color: var(--blue); }
  .pill-muted { background: rgba(148,163,184,.12); color: var(--muted); }
  .meta-row {
    display: flex; flex-wrap: wrap; gap: 18px; font-size: 12.5px; color: var(--muted);
  }
  .meta-row strong { color: var(--text); font-weight: 600; }
  .empty { text-align: center; color: var(--muted); padding: 24px 8px; font-size: 13px; }
</style>
</head>
<body>
<div class="wrap">
  <div class="topbar">
    <div class="title">
      <div class="dot" id="liveDot"></div>
      <div>
        <h1>iFlyTerm Relay 实时看板</h1>
        <div class="sub" id="subMeta">加载中...</div>
      </div>
    </div>
    <div class="actions">
      <button id="btnToggleAuto">自动刷新: 开 (5s)</button>
      <button id="btnRefresh">立即刷新</button>
    </div>
  </div>

  <div class="grid">
    <div class="kpi">
      <div class="kpi-label">当前在线电脑节点</div>
      <div class="kpi-val" style="color:var(--green)" id="kOnline">-</div>
      <div class="kpi-sub" id="kOnlineSub">峰值 - / 上限 -</div>
      <div class="bar"><div id="barNodes" style="width:0%;background:var(--green)"></div></div>
    </div>
    <div class="kpi">
      <div class="kpi-label">活跃手机隧道会话</div>
      <div class="kpi-val" style="color:var(--blue)" id="kActive">-</div>
      <div class="kpi-sub" id="kActiveSub">峰值 - · 等待中 -</div>
      <div class="bar"><div id="barSessions" style="width:0%;background:var(--blue)"></div></div>
    </div>
    <div class="kpi">
      <div class="kpi-label">今日活跃电脑 (DAU)</div>
      <div class="kpi-val" style="color:var(--purple)" id="kDAU">-</div>
      <div class="kpi-sub">按匿名 NodeID 去重</div>
    </div>
    <div class="kpi">
      <div class="kpi-label">近 7 日活跃电脑 (WAU)</div>
      <div class="kpi-val" style="color:var(--amber)" id="kWAU">-</div>
      <div class="kpi-sub" id="kTotalSess">累计建连 - 次</div>
    </div>
    <div class="kpi">
      <div class="kpi-label">累计转发密文流量</div>
      <div class="kpi-val" id="kBytes">-</div>
      <div class="kpi-sub">零信任端到端加密</div>
    </div>
    <div class="kpi">
      <div class="kpi-label">安全拦截与限流</div>
      <div class="kpi-val" style="color:var(--red)" id="kSec">-</div>
      <div class="kpi-sub" id="kSecSub">鉴权失败 - · 封禁 IP -</div>
    </div>
  </div>

  <div class="panel">
    <div class="panel-hdr">
      <span>近 24 小时在线趋势（5 分钟采样）</span>
      <div class="legend">
        <span><i class="swatch" style="background:var(--green)"></i>在线电脑</span>
        <span><i class="swatch" style="background:var(--blue)"></i>活跃隧道</span>
      </div>
    </div>
    <svg id="chart" viewBox="0 0 800 170" preserveAspectRatio="none"></svg>
  </div>

  <div class="panel">
    <div class="panel-hdr">
      <span>当前在线电脑节点</span>
      <span class="sub" id="nodeCountLabel">0 台在线</span>
    </div>
    <div style="overflow-x:auto">
      <table>
        <thead>
          <tr><th>匿名节点 ID</th><th>主机名 / 等级</th><th>活跃隧道</th><th>来源 IP</th><th>持续在线</th></tr>
        </thead>
        <tbody id="nodeBody">
          <tr><td colspan="5" class="empty">暂无在线节点</td></tr>
        </tbody>
      </table>
    </div>
  </div>

  <div class="panel">
    <div class="panel-hdr"><span>运行时健康状态</span></div>
    <div class="meta-row" id="rtMeta">加载中...</div>
  </div>
</div>

<script>
const $ = id => document.getElementById(id);
let autoRefresh = true;
let timer = null;

function fmtBytes(b) {
  if (!b || b < 0) return '0 B';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0, v = b;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return (i === 0 ? v : v.toFixed(i >= 3 ? 2 : 1)) + ' ' + u[i];
}
function fmtDur(sec) {
  sec = Math.max(0, Math.floor(sec || 0));
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  if (d > 0) return d + '天 ' + h + '小时';
  if (h > 0) return h + '小时 ' + m + '分';
  if (m > 0) return m + '分 ' + s + '秒';
  return s + '秒';
}
function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

function renderChart(points) {
  const svg = $('chart');
  if (!points || points.length === 0) {
    svg.innerHTML = '<text x="400" y="90" text-anchor="middle" fill="#64748b" font-size="13">暂无采样数据</text>';
    return;
  }
  const W = 800, H = 170, padL = 34, padR = 14, padT = 14, padB = 24;
  const cw = W - padL - padR, ch = H - padT - padB;
  let maxY = 1;
  for (const p of points) {
    if (p.nodes > maxY) maxY = p.nodes;
    if (p.active > maxY) maxY = p.active;
  }
  const stepX = points.length > 1 ? cw / (points.length - 1) : 0;
  const yOf = v => padT + ch - (v / maxY) * ch;

  let grid = '';
  for (let i = 0; i <= 3; i++) {
    const y = padT + (ch * i / 3);
    const val = Math.round(maxY * (1 - i / 3));
    grid += '<line x1="'+padL+'" y1="'+y+'" x2="'+(W-padR)+'" y2="'+y+'" stroke="#1e293b" stroke-width="1"/>';
    grid += '<text x="'+(padL-6)+'" y="'+(y+4)+'" text-anchor="end" fill="#64748b" font-size="10">'+val+'</text>';
  }
  const poly = key => points.map((p, idx) => (padL + idx * stepX).toFixed(1) + ',' + yOf(p[key]).toFixed(1)).join(' ');
  const firstT = new Date(points[0].ts * 1000).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'});
  const lastT = new Date(points[points.length - 1].ts * 1000).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'});
  let series = '';
  if (points.length === 1) {
    const cx = (padL + cw / 2).toFixed(1);
    series = '<circle cx="'+cx+'" cy="'+yOf(points[0].active).toFixed(1)+'" r="4" fill="#38bdf8"/>'
      + '<circle cx="'+cx+'" cy="'+yOf(points[0].nodes).toFixed(1)+'" r="4" fill="#34d399"/>';
  } else {
    series = '<polyline fill="none" stroke="#38bdf8" stroke-width="2" points="' + poly('active') + '"/>'
      + '<polyline fill="none" stroke="#34d399" stroke-width="2.2" points="' + poly('nodes') + '"/>';
  }

  svg.innerHTML = grid
    + series
    + '<text x="'+padL+'" y="'+(H-6)+'" fill="#64748b" font-size="10">'+esc(firstT)+'</text>'
    + '<text x="'+(W-padR)+'" y="'+(H-6)+'" text-anchor="end" fill="#64748b" font-size="10">'+esc(lastT)+'</text>';
}

async function loadStats() {
  try {
    const res = await fetch('/api/stats', { cache: 'no-store' });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    const d = await res.json();
    $('liveDot').style.background = 'var(--green)';
    $('subMeta').textContent = (d.public_host ? d.public_host + ' · ' : '')
      + '已运行 ' + fmtDur(d.uptime_sec)
      + ' · 更新于 ' + new Date(d.server_time).toLocaleTimeString();

    $('kOnline').textContent = d.online_nodes;
    $('kOnlineSub').textContent = '免费 ' + (d.public_online_nodes || 0) + '/' + (d.public_max_nodes || d.max_nodes)
      + ' · VIP ' + (d.vip_online_nodes || 0) + ' · 峰值 ' + d.peak_nodes + ' / 总上限 ' + d.max_nodes;
    $('barNodes').style.width = Math.min(100, d.max_nodes > 0 ? (d.online_nodes * 100 / d.max_nodes) : 0) + '%';

    $('kActive').textContent = d.active_sessions;
    $('kActiveSub').textContent = '免费池 ' + (d.public_sessions || 0) + '/' + (d.public_max_sessions || d.max_sessions)
      + ' · 峰值 ' + d.peak_sessions + ' · 建连中 ' + d.pending_sessions;
    $('barSessions').style.width = Math.min(100, d.max_sessions > 0 ? (d.active_sessions * 100 / d.max_sessions) : 0) + '%';

    $('kDAU').textContent = d.dau_nodes;
    $('kWAU').textContent = d.wau_nodes;
    $('kTotalSess').textContent = '累计建连 ' + d.total_sessions + ' 次';
    $('kBytes').textContent = fmtBytes(d.total_bytes_relayed);

    const secTotal = (d.total_auth_fails || 0) + (d.total_rate_limited || 0);
    $('kSec').textContent = secTotal;
    $('kSecSub').textContent = '鉴权失败 ' + d.total_auth_fails + ' · 限流 ' + d.total_rate_limited + ' · 封禁IP ' + d.banned_ips;

    renderChart(d.trend || []);

    const nodes = d.nodes || [];
    $('nodeCountLabel').textContent = nodes.length + ' 台在线';
    if (nodes.length === 0) {
      $('nodeBody').innerHTML = '<tr><td colspan="5" class="empty">暂无在线电脑节点</td></tr>';
    } else {
      $('nodeBody').innerHTML = nodes.map(n =>
        '<tr>'
        + '<td class="mono" title="' + esc(n.node_id) + '">' + esc(n.node_short) + '…</td>'
        + '<td>' + (n.host_label ? esc(n.host_label) + ' ' : '')
        + '<span class="pill ' + (n.tier === 'vip' ? 'pill-green' : 'pill-blue') + '">' + esc((n.tier || 'vip').toUpperCase()) + '</span></td>'
        + '<td><span class="pill ' + (Number(n.active_sessions) > 0 ? 'pill-blue' : 'pill-muted') + '">' + Number(n.active_sessions || 0) + ' 条隧道</span></td>'
        + '<td class="mono">' + esc(n.client_ip || '-') + '</td>'
        + '<td>' + fmtDur(n.uptime_sec) + '</td>'
        + '</tr>'
      ).join('');
    }

    const tr = d.trust || {};
    const revTxt = tr.revocations_enabled
      ? (tr.revocations_expired ? '<strong style="color:var(--red)">已硬过期(免费池熔断)</strong>' : ('<strong>#' + (tr.revocations_serial || 0) + ' 正常</strong>'))
      : '<strong>未启用</strong>';
    $('rtMeta').innerHTML =
      '<span>Goroutines: <strong>' + Number(d.goroutines || 0) + '</strong></span>'
      + '<span>Heap 内存: <strong>' + Number(d.heap_alloc_mb || 0).toFixed(1) + ' MB</strong></span>'
      + '<span>系统内存: <strong>' + Number(d.sys_mem_mb || 0).toFixed(1) + ' MB</strong></span>'
      + '<span>GC 次数: <strong>' + Number(d.num_gc || 0) + '</strong></span>'
      + '<span>已绑免费用户: <strong>' + Number(d.bound_free_users || 0) + '</strong></span>'
      + '<span>网页会话/隧道: <strong>' + Number(d.web_sessions || 0) + ' / ' + Number(d.web_active_tunnels || 0) + '</strong></span>'
      + '<span>吊销列表: ' + revTxt + '</span>'
      + '<span>目录版本: <strong>#' + Number(tr.directory_serial || 0) + '</strong></span>'
      + '<span>鉴权模式: <strong>' + (d.anonymous_mode ? '匿名开放' : (tr.issuer_key_count > 0 ? '双模(VIP+ift1)' : 'HMAC 令牌')) + '</strong></span>';
  } catch (e) {
    $('liveDot').style.background = 'var(--red)';
    $('subMeta').textContent = '刷新失败: ' + e.message;
  }
}

$('btnRefresh').onclick = loadStats;
$('btnToggleAuto').onclick = () => {
  autoRefresh = !autoRefresh;
  $('btnToggleAuto').textContent = autoRefresh ? '自动刷新: 开 (5s)' : '自动刷新: 关';
  if (autoRefresh) loadStats();
};
loadStats();
timer = setInterval(() => { if (autoRefresh) loadStats(); }, 5000);
</script>
</body>
</html>
`
