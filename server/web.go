package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed assets/xterm/xterm.js.gz assets/xterm/xterm.css assets/xterm/addon-fit.js assets/xterm/addon-webgl.js.gz
var xtermFS embed.FS

//go:embed assets/web/index.html assets/web/theme.js assets/web/styles.css assets/web/api.js assets/web/remote_web.js assets/web/markdown.js assets/web/sequence_diagram.js assets/web/agent_protocol.js assets/web/store.js assets/web/components.js assets/web/fed.js assets/web/inline_term.js assets/web/workbench.js assets/web/session_files.js assets/web/share.js assets/web/role_validation.js assets/web/voice_input.js assets/web/wave3_panels.js assets/web/app.js assets/web/icons/*.svg
var webChatFS embed.FS

const (
	webChatCSP      = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; connect-src 'self' ws: wss:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
	terminalPageCSP = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; connect-src 'self' ws: wss:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
)

// webChatAssetTypes defines an explicit allowlist and fixed Content-Type for /assets/web/*
// so ES Modules never break on Windows registries that map .js to text/plain under nosniff.
var webChatAssetTypes = map[string]string{
	"theme.js":            "application/javascript; charset=utf-8",
	"styles.css":          "text/css; charset=utf-8",
	"api.js":              "application/javascript; charset=utf-8",
	"remote_web.js":       "application/javascript; charset=utf-8",
	"markdown.js":         "application/javascript; charset=utf-8",
	"sequence_diagram.js": "application/javascript; charset=utf-8",
	"agent_protocol.js":   "application/javascript; charset=utf-8",
	"store.js":            "application/javascript; charset=utf-8",
	"components.js":       "application/javascript; charset=utf-8",
	"fed.js":              "application/javascript; charset=utf-8",
	"inline_term.js":      "application/javascript; charset=utf-8",
	"workbench.js":        "application/javascript; charset=utf-8",
	"session_files.js":    "application/javascript; charset=utf-8",
	"share.js":            "application/javascript; charset=utf-8",
	"role_validation.js":  "application/javascript; charset=utf-8",
	"voice_input.js":      "application/javascript; charset=utf-8",
	"wave3_panels.js":     "application/javascript; charset=utf-8",
	"app.js":              "application/javascript; charset=utf-8",
	"icons/claude.svg":    "image/svg+xml; charset=utf-8",
	"icons/codex.svg":     "image/svg+xml; charset=utf-8",
	"icons/agy.svg":       "image/svg+xml; charset=utf-8",
	"icons/astudio.svg":   "image/svg+xml; charset=utf-8",
	"icons/pi.svg":        "image/svg+xml; charset=utf-8",
}

const (
	maxWebHTTPConns       = 512
	webAuthFailWindow     = 60 * time.Second
	webAuthFailSoftThresh = 10
	webAuthFailHardThresh = 30
	webAuthFailMaxEntries = 512
)

var (
	webDaemonStartNano = time.Now().UnixNano()
	lazyGzipCache      sync.Map // cacheKey (string) -> []byte
)

type preparedStaticAsset struct {
	contentType string
	raw         []byte
	gz          []byte // non-nil only when source asset was already embedded as .gz
	etag        string
}

var (
	webChatAssetsOnce sync.Once
	webChatAssets     map[string]preparedStaticAsset

	xtermAssetsOnce sync.Once
	xtermAssets     map[string]preparedStaticAsset
)

func computeTruncatedWeakETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return fmt.Sprintf(`W/"%x"`, sum[:8])
}

func compressGzipBytes(raw []byte) []byte {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil
	}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil
	}
	if err := zw.Close(); err != nil {
		return nil
	}
	return buf.Bytes()
}

func lazyGzipForAsset(asset preparedStaticAsset) []byte {
	if len(asset.gz) > 0 {
		return asset.gz
	}
	if len(asset.raw) == 0 {
		return nil
	}
	key := asset.etag
	if key != "" {
		if cached, ok := lazyGzipCache.Load(key); ok {
			if b, ok := cached.([]byte); ok && len(b) > 0 {
				return b
			}
		}
	}
	gz := compressGzipBytes(asset.raw)
	if len(gz) > 0 && key != "" {
		actual, _ := lazyGzipCache.LoadOrStore(key, gz)
		if b, ok := actual.([]byte); ok && len(b) > 0 {
			return b
		}
	}
	return gz
}

func decompressGzipBytes(gz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func ensureWebChatAssetCache() map[string]preparedStaticAsset {
	webChatAssetsOnce.Do(func() {
		m := make(map[string]preparedStaticAsset, len(webChatAssetTypes))
		for name, ct := range webChatAssetTypes {
			raw, err := webChatFS.ReadFile("assets/web/" + name)
			if err != nil {
				continue
			}
			// Do NOT pre-compress at startup; gzip is lazily computed & cached on first gzip request.
			m[name] = preparedStaticAsset{
				contentType: ct,
				raw:         raw,
				etag:        computeTruncatedWeakETag(raw),
			}
		}
		webChatAssets = m
	})
	return webChatAssets
}

func ensureXtermAssetCache() map[string]preparedStaticAsset {
	xtermAssetsOnce.Do(func() {
		specs := []struct {
			route       string
			embedPath   string
			contentType string
			preGzipped  bool
		}{
			{"/assets/xterm/xterm.js", "assets/xterm/xterm.js.gz", "application/javascript; charset=utf-8", true},
			{"/assets/xterm/addon-fit.js", "assets/xterm/addon-fit.js", "application/javascript; charset=utf-8", false},
			{"/assets/xterm/addon-webgl.js", "assets/xterm/addon-webgl.js.gz", "application/javascript; charset=utf-8", true},
			{"/assets/xterm/xterm.css", "assets/xterm/xterm.css", "text/css; charset=utf-8", false},
		}
		m := make(map[string]preparedStaticAsset, len(specs))
		for _, sp := range specs {
			data, err := xtermFS.ReadFile(sp.embedPath)
			if err != nil {
				continue
			}
			var raw, gz []byte
			if sp.preGzipped {
				gz = data
				raw, err = decompressGzipBytes(data)
				if err != nil {
					continue
				}
			} else {
				raw = data
			}
			m[sp.route] = preparedStaticAsset{
				contentType: sp.contentType,
				raw:         raw,
				gz:          gz,
				etag:        computeTruncatedWeakETag(raw),
			}
		}
		xtermAssets = m
	})
	return xtermAssets
}

// limitedListener caps active simultaneous TCP connections to protect the local HTTP server
// against connection exhaustion without adding external dependencies.
type limitedListener struct {
	net.Listener
	sem       chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

func newLimitedListener(ln net.Listener, maxConns int) net.Listener {
	if ln == nil || maxConns <= 0 {
		return ln
	}
	return &limitedListener{
		Listener: ln,
		sem:      make(chan struct{}, maxConns),
		done:     make(chan struct{}),
	}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: conn, release: func() { <-l.sem }}, nil
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

type authFailBucket struct {
	fails     int
	windowEnd time.Time
}

// webAuthFailLimiter applies lightweight per-IP backoff after repeated consecutive 401 failures
// without affecting normal authenticated requests.
type webAuthFailLimiter struct {
	mu      sync.Mutex
	buckets map[string]authFailBucket
	nowFn   func() time.Time
}

func newWebAuthFailLimiter() *webAuthFailLimiter {
	return &webAuthFailLimiter{
		buckets: make(map[string]authFailBucket),
		nowFn:   time.Now,
	}
}

func clientIPKeyFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	return strings.Trim(host, "[]")
}

func (l *webAuthFailLimiter) RecordSuccess(ip string) {
	if l == nil || ip == "" {
		return
	}
	l.mu.Lock()
	delete(l.buckets, ip)
	l.mu.Unlock()
}

// RecordFailure records a failed auth attempt for ip and returns (backoffDelay, hardBlocked).
func (l *webAuthFailLimiter) RecordFailure(ip string) (time.Duration, bool) {
	if l == nil || ip == "" {
		return 0, false
	}
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) >= webAuthFailMaxEntries {
		for k, b := range l.buckets {
			if now.After(b.windowEnd) {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) >= webAuthFailMaxEntries {
			for k := range l.buckets {
				delete(l.buckets, k)
				break
			}
		}
	}
	b := l.buckets[ip]
	if now.After(b.windowEnd) {
		b = authFailBucket{fails: 0, windowEnd: now.Add(webAuthFailWindow)}
	}
	b.fails++
	b.windowEnd = now.Add(webAuthFailWindow)
	l.buckets[ip] = b
	if b.fails >= webAuthFailHardThresh {
		return 0, true
	}
	if b.fails >= webAuthFailSoftThresh {
		delay := time.Duration(b.fails-webAuthFailSoftThresh+1) * 150 * time.Millisecond
		if delay > 1500*time.Millisecond {
			delay = 1500 * time.Millisecond
		}
		return delay, false
	}
	return 0, false
}

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, rawPart := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		enc, params, hasParams := strings.Cut(part, ";")
		enc = strings.ToLower(strings.TrimSpace(enc))
		if enc != "gzip" && enc != "*" {
			continue
		}
		if !hasParams {
			return true
		}
		qAllowed := true
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
					qAllowed = false
				}
			}
		}
		if qAllowed {
			return true
		}
	}
	return false
}

func stripWeakETag(tag string) string {
	t := strings.TrimSpace(tag)
	if strings.HasPrefix(t, "W/") || strings.HasPrefix(t, "w/") {
		t = strings.TrimSpace(t[2:])
	}
	return t
}

func ifNoneMatchHit(headerVal, etag string) bool {
	if headerVal == "" || etag == "" {
		return false
	}
	target := stripWeakETag(etag)
	for _, part := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		if stripWeakETag(cand) == target {
			return true
		}
	}
	return false
}

func servePreparedStaticAsset(w http.ResponseWriter, r *http.Request, asset preparedStaticAsset, cacheControl string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Cache-Control", cacheControl)
	if asset.etag != "" {
		w.Header().Set("ETag", asset.etag)
	}
	w.Header().Add("Vary", "Accept-Encoding")
	if ifNoneMatchHit(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	payload := asset.raw
	if acceptsGzip(r) {
		if gz := lazyGzipForAsset(asset); len(gz) > 0 {
			w.Header().Set("Content-Encoding", "gzip")
			payload = gz
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(payload)
}

func isTopLevelWebDocPath(p string) bool {
	return p == "/" || p == "/chat" || p == "/terminal"
}

func canonicalWebDocPath(p string) (string, bool) {
	switch p {
	case "/":
		return "/", true
	case "/chat":
		return "/chat", true
	case "/terminal":
		return "/terminal", true
	default:
		return "", false
	}
}

// buildTokenStrippedRedirectTarget constructs a safe relative redirect target for top-level
// GET document requests that presented ?token=..., preserving safe query parameters (such as
// embed=1, pid, conv, mode) while preventing Open Redirect via fixed allowlisted paths.
func buildTokenStrippedRedirectTarget(r *http.Request) (string, bool) {
	if r == nil || r.Method != http.MethodGet || r.URL == nil {
		return "", false
	}
	basePath, ok := canonicalWebDocPath(r.URL.Path)
	if !ok {
		return "", false
	}
	q := r.URL.Query()
	q.Del("token")
	if enc := q.Encode(); enc != "" {
		return basePath + "?" + enc, true
	}
	return basePath, true
}

func shouldServeTerminalPage(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if r.URL.Path == "/terminal" {
		return true
	}
	q := r.URL.Query()
	if q.Get("embed") == "1" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(q.Get("mode")), "terminal")
}

var errDesktopTerminalUnsupported = errors.New("当前系统暂不支持远程拉起桌面终端窗口")

func serveTerminalHTML(w http.ResponseWriter) {
	desktopSupported := "false"
	if runtime.GOOS == "windows" {
		desktopSupported = "true"
	}
	html := strings.Replace(webIndexHTML, "{{DESKTOP_OPEN_SUPPORTED}}", desktopSupported, 1)
	w.Header().Set("Content-Security-Policy", terminalPageCSP)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	_, _ = w.Write([]byte(html))
}

func handleOpenSessionInDesktopTerminal(
	w http.ResponseWriter,
	r *http.Request,
	listSessions func() []liveSession,
	openFn func(SessionInfo) error,
) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		PID uint32 `json:"pid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	pid := req.PID
	if pid == 0 {
		if raw := strings.TrimSpace(r.URL.Query().Get("pid")); raw != "" {
			if parsed, err := strconv.ParseUint(raw, 10, 32); err == nil {
				pid = uint32(parsed)
			}
		}
	}
	if pid == 0 {
		http.Error(w, "missing pid", http.StatusBadRequest)
		return
	}
	if isAStudioVirtualPID(pid) {
		http.Error(w, "AStudio 远程会话不支持在本地桌面终端打开", http.StatusBadRequest)
		return
	}
	var target *liveSession
	for _, s := range listSessions() {
		if s.Info.PID == pid {
			cp := s
			target = &cp
			break
		}
	}
	if target == nil {
		http.Error(w, "未找到运行中的终端会话", http.StatusNotFound)
		return
	}
	if err := openFn(target.Info); err != nil {
		if errors.Is(err, errDesktopTerminalUnsupported) {
			http.Error(w, err.Error(), http.StatusNotImplemented)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":       true,
		"pid":      target.Info.PID,
		"headless": target.Info.Headless,
	})
}

func buildUITicketStrippedRedirectTarget(r *http.Request) (string, bool) {
	if r == nil || r.Method != http.MethodGet || r.URL == nil {
		return "", false
	}
	basePath, ok := canonicalWebDocPath(r.URL.Path)
	if !ok {
		return "", false
	}
	q := r.URL.Query()
	if strings.TrimSpace(q.Get("ui_ticket")) == "" {
		return "", false
	}
	q.Del("ui_ticket")
	if enc := q.Encode(); enc != "" {
		return basePath + "?" + enc, true
	}
	return basePath, true
}

func isBrowserHTMLNavigation(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")), "navigate") {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func serveWebChatHTML(w http.ResponseWriter) {
	serveWebChatHTMLWithNonce(w, nil, nil)
}

func serveWebChatHTMLWithNonce(w http.ResponseWriter, r *http.Request, uiNonces *fedUINonceManager) {
	raw, err := webChatFS.ReadFile("assets/web/index.html")
	if err != nil {
		http.Error(w, "web chat UI unavailable", http.StatusInternalServerError)
		return
	}
	ver := url.QueryEscape(currentVersion())
	html := strings.ReplaceAll(string(raw), "{{ASSET_VER}}", ver)
	// P0-1 & W1-P1-BOOT: NEVER issue a privileged browser session or inject uiNonce to Bearer/CLI/MCP callers;
	// NEVER echo uiNonce in HTTP response headers. On browser HTML navigations redeeming `?ui_ticket=`,
	// 302-strip ui_ticket from the URL immediately after setting iflyterm_ui_sid to prevent Referer/history leaks.
	if uiNonces != nil && r != nil {
		redeemed, uiNonce := uiNonces.RedeemOrVerifyForBrowserHTML(w, r)
		if redeemed && isBrowserHTMLNavigation(r) {
			if target, ok := buildUITicketStrippedRedirectTarget(r); ok {
				w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
				w.Header().Set("Referrer-Policy", "no-referrer")
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
		}
		if uiNonce != "" {
			metaTag := fmt.Sprintf(`<meta name="iflyterm-ui-nonce" content="%s">`, uiNonce)
			if idx := strings.Index(html, "</head>"); idx >= 0 {
				html = html[:idx] + metaTag + "\n" + html[idx:]
			}
		}
	}
	w.Header().Set("Content-Security-Policy", webChatCSP)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	_, _ = w.Write([]byte(html))
}

func serveWebChatAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/assets/web/")
	asset, ok := ensureWebChatAssetCache()[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	servePreparedStaticAsset(w, r, asset, "no-cache")
}

func registerXtermAssetRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	assets := ensureXtermAssetCache()
	for _, route := range []string{
		"/assets/xterm/xterm.js",
		"/assets/xterm/addon-fit.js",
		"/assets/xterm/addon-webgl.js",
		"/assets/xterm/xterm.css",
	} {
		routePath := route
		mux.HandleFunc(routePath, func(w http.ResponseWriter, r *http.Request) {
			if !checkAuth(w, r) {
				return
			}
			asset, ok := assets[routePath]
			if !ok {
				http.NotFound(w, r)
				return
			}
			servePreparedStaticAsset(w, r, asset, "private, max-age=86400")
		})
	}
}

func registerWebHealthRoute(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	if mux == nil {
		return
	}
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "GET or HEAD only", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"version": currentVersion(),
			"pid":     os.Getpid(),
			"role":    "web-daemon",
		})
	})
}

// webFaviconSVG is a minimal embedded brand icon served on GET/HEAD /favicon.ico
// so direct-connect and relayed browser sessions never log 404 favicon errors.
const webFaviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#0f172a"/><path d="M8.5 11.5L14 16l-5.5 4.5" fill="none" stroke="#38bdf8" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/><path d="M16.5 20.5h7" fill="none" stroke="#e2e8f0" stroke-width="2.6" stroke-linecap="round"/></svg>`

var webFaviconETag = computeTruncatedWeakETag([]byte(webFaviconSVG))

func serveWebFavicon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", webFaviconETag)
	if ifNoneMatchHit(r.Header.Get("If-None-Match"), webFaviconETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(webFaviconSVG)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.WriteString(w, webFaviconSVG)
}

func handleLocalWebSessionProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	// Fail-closed defense-in-depth: public relay web gateway sessions are answered by
	// tailterm-relay before proxying and must never receive a local direct-mode payload.
	if ra, ok := RelayAuthFromContext(r.Context()); ok && ra.IsWebGateway() {
		http.Error(w, "Forbidden: route not permitted for web gateway session", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"remote": false,
		"mode":   "local",
	})
}

func registerWebPageRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	registerWebPageRoutesWithNonce(mux, checkAuth, nil)
}

func registerWebPageRoutesWithNonce(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool, uiNonces *fedUINonceManager) {
	mux.HandleFunc("/favicon.ico", serveWebFavicon)
	mux.HandleFunc("/_web/api/session", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		handleLocalWebSessionProbe(w, r)
	})
	mux.HandleFunc("/assets/web/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		serveWebChatAsset(w, r)
	})
	mux.HandleFunc("/chat", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat" {
			http.NotFound(w, r)
			return
		}
		if !checkAuth(w, r) {
			return
		}
		serveWebChatHTMLWithNonce(w, r, uiNonces)
	})
	mux.HandleFunc("/terminal", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/terminal" {
			http.NotFound(w, r)
			return
		}
		if !checkAuth(w, r) {
			return
		}
		serveTerminalHTML(w)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if !checkAuth(w, r) {
			return
		}
		if shouldServeTerminalPage(r) {
			serveTerminalHTML(w)
			return
		}
		serveWebChatHTMLWithNonce(w, r, uiNonces)
	})
}

func loadOrCreateWebToken() string {
	p := filepath.Join(stateRootDir(), "web-token")
	if raw, err := os.ReadFile(p); err == nil {
		tok := strings.TrimSpace(string(raw))
		if len(tok) >= 32 {
			return tok
		}
	}
	tok := randomHexToken(24)
	_ = os.WriteFile(p, []byte(tok+"\n"), 0600)
	return tok
}

var (
	tsIPCacheMu sync.Mutex
	tsIPCacheAt time.Time
	tsIPCached  string
)

// isTailscaleInterfaceName identifies OS interfaces belonging to Tailscale (e.g. tailscale0, Tailscale).
func isTailscaleInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(low, "tailscale")
}

// isUtunInterfaceName identifies BSD/macOS utun interfaces that may host Tailscale.
func isUtunInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(low, "utun")
}

// queryTailscaleCLIIPv4 queries `tailscale ip -4` with a tight timeout for macOS/utun verification.
func queryTailscaleCLIIPv4() string {
	bin, err := exec.LookPath("tailscale")
	if err != nil && runtime.GOOS == "darwin" {
		const macAppCLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
		if fi, serr := os.Stat(macAppCLI); serr == nil && !fi.IsDir() {
			bin = macAppCLI
			err = nil
		}
	}
	if err != nil || bin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "ip", "-4")
	configureHiddenCmd(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	for _, line := range strings.Split(string(out), "\n") {
		ip := net.ParseIP(strings.TrimSpace(line))
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil && cgnat.Contains(v4) {
			return v4.String()
		}
	}
	return ""
}

// detectTailscaleIPv4 returns the verified Tailscale CGNAT (100.64.0.0/10) IPv4 address,
// refusing to mistake ordinary ISP CGNAT interfaces (eth0/en0/Ethernet) for Tailscale.
func detectTailscaleIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	utunCandidates := make(map[string]bool)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		isTS := isTailscaleInterfaceName(iface.Name)
		isUtun := !isTS && isUtunInterfaceName(iface.Name)
		if !isTS && !isUtun {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 != nil && cgnat.Contains(v4) {
				if isTS {
					return v4.String()
				}
				utunCandidates[v4.String()] = true
			}
		}
	}
	if len(utunCandidates) > 0 {
		if cliIP := queryTailscaleCLIIPv4(); cliIP != "" && utunCandidates[cliIP] {
			return cliIP
		}
	}
	return ""
}

func detectTailscaleIPv4Cached() string {
	tsIPCacheMu.Lock()
	if !tsIPCacheAt.IsZero() && time.Since(tsIPCacheAt) < 15*time.Second {
		v := tsIPCached
		tsIPCacheMu.Unlock()
		return v
	}
	tsIPCacheMu.Unlock()

	v := detectTailscaleIPv4()
	tsIPCacheMu.Lock()
	tsIPCached = v
	tsIPCacheAt = time.Now()
	tsIPCacheMu.Unlock()
	return v
}

func isTrustedRemoteForLocal(remoteAddr, localAddr, tsIP string) bool {
	return isTrustedRemoteForLocalWithLAN(remoteAddr, localAddr, tsIP, false)
}

func isTrustedRemoteForLocalWithLAN(remoteAddr, localAddr, tsIP string, allowLAN bool) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	v4 := ip.To4()
	if allowLAN && v4 != nil && v4.IsPrivate() {
		return true
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	if v4 == nil || !cgnat.Contains(v4) {
		return false
	}
	if tsIP == "" {
		return false
	}
	// If local socket address is known (e.g. --bind 0.0.0.0 on a dual-homed host),
	// require the connection to arrive on the verified Tailscale interface IP.
	if localAddr != "" {
		lhost, _, lerr := net.SplitHostPort(localAddr)
		if lerr != nil {
			lhost = localAddr
		}
		if lip := net.ParseIP(lhost); lip != nil && !lip.IsUnspecified() {
			if lv4 := lip.To4(); lv4 != nil && lv4.String() != tsIP {
				return false
			}
		}
	}
	return true
}

func isTrustedRequest(r *http.Request) bool {
	return isTrustedRequestWithLAN(r, false)
}

func isTrustedRequestWithLAN(r *http.Request, allowLAN bool) bool {
	// Short-circuit loopback (and private LAN when explicitly opted in) before enumerating
	// interfaces or invoking Tailscale CLI.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	v4 := ip.To4()
	if allowLAN && v4 != nil && v4.IsPrivate() {
		return true
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	if v4 == nil || !cgnat.Contains(v4) {
		return false
	}
	localAddr := ""
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
		localAddr = la.String()
	}
	return isTrustedRemoteForLocalWithLAN(r.RemoteAddr, localAddr, detectTailscaleIPv4Cached(), allowLAN)
}

// withSecurityHeaders adds clickjacking, CSP, and MIME-sniffing defenses to all HTTP responses.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", webChatCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// isSafeFetchMetadata blocks browser framing (iframe/embed/object) and non-same-origin
// API/WS requests using Fetch Metadata headers, while permitting top-level GET document
// navigation to allowlisted web entry pages (/, /chat, /terminal).
func isSafeFetchMetadata(r *http.Request) bool {
	dest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	switch dest {
	case "iframe", "frame", "embed", "object":
		return false
	}
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if site != "" && site != "same-origin" && site != "none" {
		if r.Method == http.MethodGet && isTopLevelWebDocPath(r.URL.Path) && dest == "document" {
			return true
		}
		return false
	}
	return true
}

// isAllowedHost defends against DNS Rebinding when --no-auth is enabled by restricting
// Host headers to loopback, private LAN/Tailscale IPs, *.ts.net, tailterm.relay.local,
// or explicitly configured hosts (IFLYTERM_ALLOWED_HOSTS / WT_MIRROR_ALLOWED_HOSTS / --allowed-hosts).
func isAllowedHost(hostHeader string, extraAllowed map[string]bool) bool {
	h := strings.ToLower(strings.TrimSpace(hostHeader))
	if h == "" {
		return false
	}
	host := h
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		host = parsedHost
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "tailterm.relay.local" {
		return true
	}
	if strings.HasSuffix(host, ".ts.net") {
		return true
	}
	if extraAllowed[host] {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() {
			return true
		}
		_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
		if v4 := ip.To4(); v4 != nil && cgnat.Contains(v4) {
			return true
		}
	}
	return false
}

// isRemoteOrMobileClient distinguishes mobile app / remote relay / LAN clients from a
// local desktop web browser tab or public web gateway session so neither local browsing nor
// idle remote web tabs ever hijack desktop GIT_ASKPASS/SSH_ASKPASS prompts (P1-1).
func isRemoteOrMobileClient(r *http.Request) bool {
	if r == nil {
		return false
	}
	if ra, isRelay := RelayAuthFromContext(r.Context()); isRelay {
		// Strictly exclude RelayTransportWeb (and unknown transports) from TouchMobileActivity().
		return ra.IsMobileMTLS()
	}
	if r.URL != nil && r.URL.Query().Get("embed") == "1" {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	if ip == nil {
		return false
	}
	return !ip.IsLoopback()
}

// isSameOrigin blocks cross-site browser requests (CSWSH/CSRF) while allowing
// direct navigation and same-origin WebSocket connections with zero UX friction.
func isSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// peekSessionTitle connects briefly to an older wt-mirror session that doesn't yet report
// live OSC 0/2 titles in SessionInfo, reads its initial snapshot, and extracts the latest title.
func peekSessionTitle(sf SessionFile) string {
	conn, err := net.DialTimeout("tcp", sf.Addr, 250*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(400 * time.Millisecond))

	authPayload, _ := json.Marshal(authRequest{
		Token:    sf.Token,
		ReadOnly: true,
		Client:   "title-peek",
	})
	if err := writeFrame(conn, msgAuth, authPayload); err != nil {
		return ""
	}
	typ, _, err := readFrame(conn)
	if err != nil || typ != msgAuthOK {
		return ""
	}
	typ, snap, err := readFrame(conn)
	if err != nil || typ != msgOut {
		return ""
	}
	return extractLastOSCTitle(snap)
}

func sanitizeTabCwd(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Reject UNC paths, Win32 device paths, control chars, and wt.exe semicolon command separators.
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ';' {
			return ""
		}
	}
	cleaned := filepath.Clean(s)
	if strings.HasPrefix(cleaned, `\\`) || !filepath.IsAbs(cleaned) {
		return ""
	}
	fi, err := os.Stat(cleaned)
	if err != nil || !fi.IsDir() {
		return ""
	}
	return cleaned
}

func resolveSpawnCwd(cwd string) string {
	for _, cand := range []string{
		cwd,
		os.Getenv("IFLYTERM_DEFAULT_CWD"),
		os.Getenv("WT_MIRROR_DEFAULT_CWD"),
	} {
		if c := sanitizeTabCwd(cand); c != "" {
			return c
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if c := sanitizeTabCwd(home); c != "" {
			return c
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if c := sanitizeTabCwd(wd); c != "" {
			return c
		}
	}
	return "."
}

func newWebCheckAuth(token string, noAuth, allowLAN bool, allowedHosts map[string]bool, relayMgr *RelayManager) func(http.ResponseWriter, *http.Request) bool {
	failLimiter := newWebAuthFailLimiter()
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !isSafeFetchMetadata(r) {
			http.Error(w, "Forbidden: unsafe cross-site or embedded fetch blocked", http.StatusForbidden)
			return false
		}
		if ra, ok := RelayAuthFromContext(r.Context()); ok {
			if ra.IsMobileMTLS() {
				if relayMgr == nil || !relayMgr.IsDeviceAuthorized(ra.MobileDeviceFP) {
					http.Error(w, "Forbidden: relay device revoked", http.StatusForbidden)
					return false
				}
				if !isSameOrigin(r) {
					http.Error(w, "Forbidden: cross-origin blocked", http.StatusForbidden)
					return false
				}
				return true
			}
			if ra.IsWebGateway() {
				if relayMgr == nil || !relayMgr.IsWebSessionAuthorized(ra.WebSessionID, ra.GatewayFP) {
					http.Error(w, "Forbidden: web session expired or revoked", http.StatusForbidden)
					return false
				}
				if isWebGatewayBlockedPCRoute(r) {
					http.Error(w, "Forbidden: route not permitted for web gateway session", http.StatusForbidden)
					return false
				}
				if !isSameOrigin(r) {
					http.Error(w, "Forbidden: cross-origin blocked", http.StatusForbidden)
					return false
				}
				return true
			}
			http.Error(w, "Forbidden: unknown relay transport", http.StatusForbidden)
			return false
		}
		if !isTrustedRequestWithLAN(r, allowLAN) {
			if allowLAN {
				http.Error(w, "Forbidden: LAN/Tailscale/loopback only", http.StatusForbidden)
			} else {
				http.Error(w, "Forbidden: Tailscale/loopback only (start with --allow-lan for private LAN direct mode)", http.StatusForbidden)
			}
			return false
		}
		if !isSameOrigin(r) {
			http.Error(w, "Forbidden: cross-origin blocked", http.StatusForbidden)
			return false
		}
		if noAuth {
			if !isAllowedHost(r.Host, allowedHosts) {
				http.Error(w, "Forbidden: host not allowed in --no-auth mode (configure IFLYTERM_ALLOWED_HOSTS or enable token auth)", http.StatusForbidden)
				return false
			}
			return true
		}
		clientIP := clientIPKeyFromRequest(r)
		if q := r.URL.Query().Get("token"); q != "" {
			if subtle.ConstantTimeCompare([]byte(q), []byte(token)) == 1 {
				failLimiter.RecordSuccess(clientIP)
				isSecure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
				http.SetCookie(w, &http.Cookie{
					Name:     "wt_mirror_token",
					Value:    token,
					Path:     "/",
					HttpOnly: true,
					Secure:   isSecure,
					SameSite: http.SameSiteLaxMode,
					MaxAge:   86400 * 30,
				})
				if target, ok := buildTokenStrippedRedirectTarget(r); ok {
					w.Header().Set("Cache-Control", "no-store")
					http.Redirect(w, r, target, http.StatusFound)
					return false
				}
				return true
			}
		}
		if c, err := r.Cookie("wt_mirror_token"); err == nil {
			if subtle.ConstantTimeCompare([]byte(c.Value), []byte(token)) == 1 {
				failLimiter.RecordSuccess(clientIP)
				return true
			}
		}
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			if subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(auth, "Bearer ")), []byte(token)) == 1 {
				failLimiter.RecordSuccess(clientIP)
				return true
			}
		}
		if delay, hardBlocked := failLimiter.RecordFailure(clientIP); hardBlocked {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Too Many Requests: repeated authentication failures", http.StatusTooManyRequests)
			return false
		} else if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return false
			}
		}
		http.Error(w, "Unauthorized: append ?token=<web-token> to URL", http.StatusUnauthorized)
		return false
	}
}

func printWebServerUsage(w io.Writer) {
	fmt.Fprint(w, `用法: iflyterm web [选项]

说明:
  前台启动 iFlyTerm Web 与移动端服务。如需后台常驻运行，请使用 iflyterm web-daemon start。

选项:
  --port, -p <端口>           监听端口（默认 7681）
  --bind, -b <地址>           指定监听 IP（默认回环 + Tailscale）
  --no-auth                   关闭 Token 鉴权（仅限可信回环/内网）
  --allow-lan                 允许同局域网私有 IP 访问
  --allowed-hosts <列表>      --no-auth 模式下额外允许的 Host（逗号分隔）
  --relay-url <wss://...>     临时指定公网中转服务地址
  --relay-token-file <路径>   从中读取中转令牌的文件路径
  --voice-api-base <URL>      语音助手外部 API Base URL
  --voice-model <模型>        语音助手模型名
  --voice-api-key-file <路径> 语音助手 API Key 文件路径
  --voice-config <路径>       语音助手配置文件路径
  --voice-no-key              允许无 API Key 调用本地语音助手模型
  --voice-from-pi             复用本机 Pi 配置作为语音助手模型
  --voice-from-agent <名称>   复用指定本机 Agent 配置作为语音助手模型
  --voice-pi-provider <名称>  指定 Pi Provider 名称
  -h, --help                  显示本帮助信息
`)
}

func runWebServerHelpIfRequested(args []string, out io.Writer) bool {
	if !hasHelpFlag(args) {
		return false
	}
	if out == nil {
		out = os.Stdout
	}
	printWebServerUsage(out)
	return true
}

func runWebServer(args []string) (exitCode int) {
	// Intercept -h / --help / help BEFORE touching stateDir, web.json, locks, ports, or Relay.
	if runWebServerHelpIfRequested(args, os.Stdout) {
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			rolledTo, _ := recordRuntimeCrashAndMaybeRollback("web", fmt.Sprintf("panic: %v", r))
			fmt.Fprintf(os.Stderr, "[iFlyTerm] web 服务发生未捕获异常 (%v)", r)
			if rolledTo != "" {
				fmt.Fprintf(os.Stderr, "，已主动冻结当前版本并自动回退至 %s", rolledTo)
			}
			fmt.Fprintln(os.Stderr, "。")
			exitCode = 1
		}
	}()
	defer func() {
		if exitCode == 0 {
			unregisterCurrentBootPID()
		}
	}()

	port := 7681
	explicitBind := ""
	noAuth := false
	allowLAN := false
	cliRelayURL := ""
	cliRelayTokenFile := ""
	var voiceFlags VoiceCLIFlags
	if err := validateNoPlaintextVoiceKeyArg(args); err != nil {
		fmt.Fprintf(os.Stderr, "[voice] %v\n", err)
		return 2
	}
	allowedHosts := make(map[string]bool)
	addAllowedHosts := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			h := strings.ToLower(strings.TrimSpace(part))
			if h != "" {
				if parsedHost, _, err := net.SplitHostPort(h); err == nil {
					h = parsedHost
				}
				allowedHosts[strings.Trim(h, "[]")] = true
			}
		}
	}
	addAllowedHosts(os.Getenv("IFLYTERM_ALLOWED_HOSTS"))
	addAllowedHosts(os.Getenv("WT_MIRROR_ALLOWED_HOSTS"))

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-auth":
			noAuth = true
		case "--allow-lan":
			allowLAN = true
		case "--allowed-hosts":
			if i+1 < len(args) {
				addAllowedHosts(args[i+1])
				i++
			}
		case "--port", "-p":
			if i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 && v < 65536 {
					port = v
				}
				i++
			}
		case "--bind", "-b":
			if i+1 < len(args) {
				explicitBind = args[i+1]
				i++
			}
		case "--relay-url":
			if i+1 < len(args) {
				cliRelayURL = strings.TrimSpace(args[i+1])
				i++
			}
		case "--relay-token-file":
			if i+1 < len(args) {
				cliRelayTokenFile = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-api-base":
			if i+1 < len(args) {
				voiceFlags.APIBase = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-model":
			if i+1 < len(args) {
				voiceFlags.Model = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-api-key-file":
			if i+1 < len(args) {
				voiceFlags.APIKeyFile = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-config":
			if i+1 < len(args) {
				voiceFlags.ConfigPath = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-no-key":
			voiceFlags.NoKey = true
		case "--voice-from-pi":
			voiceFlags.FromPi = true
		case "--voice-from-agent":
			if i+1 < len(args) {
				voiceFlags.FromAgent = strings.TrimSpace(args[i+1])
				i++
			}
		case "--voice-pi-provider":
			if i+1 < len(args) {
				voiceFlags.PiProvider = strings.TrimSpace(args[i+1])
				i++
			}
		}
	}

	voiceCfg, voiceCfgErr := loadVoiceConfig(voiceFlags, os.Getenv)
	if voiceCfgErr != nil {
		fmt.Fprintf(os.Stderr, "[voice] 配置错误: %v\n", voiceCfgErr)
		return 2
	}

	token := ""
	if !noAuth {
		token = loadOrCreateWebToken()
	}

	relayMgr, relayErr := NewRelayManager(nil, nil)
	if relayErr != nil {
		fmt.Fprintf(os.Stderr, "[relay] 初始化中转管理器失败（仅启用本地/Tailscale 模式）: %v\n", relayErr)
	}

	legacyRetry := newLegacyRetryManager()
	defer legacyRetry.Close()

	// Cache titles observed from live WS streams or legacy session peeks (with short TTL on peeks
	// so stale "✦ ..." idle titles never stick after a session resumes running).
	var titleMu sync.Mutex
	titleCache := make(map[uint32]string)
	titleCacheAt := make(map[uint32]time.Time)
	setCachedTitle := func(pid uint32, title string) {
		title = strings.TrimSpace(title)
		if title == "" {
			return
		}
		titleMu.Lock()
		titleCache[pid] = title
		titleCacheAt[pid] = time.Now()
		titleMu.Unlock()
	}
	getCachedTitle := func(pid uint32) string {
		titleMu.Lock()
		defer titleMu.Unlock()
		t := titleCache[pid]
		if t == "" || time.Since(titleCacheAt[pid]) > 20*time.Second {
			return ""
		}
		return t
	}
	getCachedTitleFresh := func(pid uint32, maxAge time.Duration) (string, bool) {
		titleMu.Lock()
		defer titleMu.Unlock()
		t := titleCache[pid]
		if t == "" {
			return "", false
		}
		if maxAge > 0 && time.Since(titleCacheAt[pid]) > maxAge {
			return t, false
		}
		return t, true
	}

	ensureWebChatAssetCache()
	ensureXtermAssetCache()

	mux := http.NewServeMux()
	checkAuth := newWebCheckAuth(token, noAuth, allowLAN, allowedHosts, relayMgr)
	registerXtermAssetRoutes(mux, checkAuth)

	mux.HandleFunc("/api/agy/auto-retry/config", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			cfg := loadAutoRetryPersistentConfigCached(false)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(cfg)
		case http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
			var patch struct {
				Enabled      *bool   `json:"enabled"`
				MaxAttempts  *int    `json:"max_attempts"`
				BaseDelaySec *int    `json:"base_delay_sec"`
				CooldownSec  *int    `json:"cooldown_sec"`
				Prompt       *string `json:"prompt"`
			}
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			saved, err := patchAutoRetryPersistentConfig(func(cur *AutoRetryPersistentConfig) {
				if patch.Enabled != nil {
					cur.Enabled = *patch.Enabled
				}
				if patch.MaxAttempts != nil {
					cur.MaxAttempts = *patch.MaxAttempts
				}
				if patch.BaseDelaySec != nil {
					cur.BaseDelaySec = *patch.BaseDelaySec
				}
				if patch.CooldownSec != nil {
					cur.CooldownSec = *patch.CooldownSec
				}
				if patch.Prompt != nil {
					cur.Prompt = *patch.Prompt
				}
			})
			if err != nil {
				var vErr autoRetryValidationError
				if errors.As(err, &vErr) {
					http.Error(w, vErr.Error(), http.StatusBadRequest)
				} else {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
				return
			}
			legacyRetry.ReloadConfig()
			go broadcastRetryConfigReload()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(saved)
		default:
			http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		}
	})

	registerWebHealthRoute(mux, checkAuth)

	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method == http.MethodDelete {
			pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
			if pidNum <= 0 {
				http.Error(w, "missing pid", http.StatusBadRequest)
				return
			}
			// Only allow closing verified wt-mirror session PIDs.
			var target *liveSession
			for _, s := range listRawLiveSessions() {
				if int(s.Info.PID) == pidNum {
					cp := s
					target = &cp
					break
				}
			}
			if target == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = terminateSessionProcess(target.Info.PID)
			_ = os.Remove(filepath.Join(sessionsDir(), fmt.Sprintf("%d.json", target.Info.PID)))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
			var req struct {
				Cwd string `json:"cwd"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			info, err := spawnNewTab(req.Cwd)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(info)
			return
		}

		sessions := listLiveSessions()
		list := make([]SessionInfo, 0, len(sessions))
		livePIDs := make(map[uint32]bool, len(sessions))
		mouseProbePIDs := make([]uint32, 0, len(sessions))
		for _, s := range sessions {
			if s.Info.ChildPID > 0 {
				mouseProbePIDs = append(mouseProbePIDs, s.Info.ChildPID)
			}
		}
		mouseCapableMap := detectMouseCapablePIDs(mouseProbePIDs)
		for _, s := range sessions {
			info := s.Info
			if info.ChildPID > 0 && mouseCapableMap[info.ChildPID] {
				info.AltMouseCapable = true
			}
			livePIDs[info.PID] = true
			if info.Title == "" || strings.EqualFold(info.Title, info.Shell) {
				if cached, fresh := getCachedTitleFresh(info.PID, 5*time.Second); fresh {
					info.Title = cached
				} else if peeked := peekSessionTitle(s.File); peeked != "" {
					setCachedTitle(info.PID, peeked)
					info.Title = peeked
				} else if cached != "" {
					info.Title = cached
				}
			} else {
				setCachedTitle(info.PID, info.Title)
			}
			if !info.AutoRetryCapable && info.AutoRetry == nil {
				info.AutoRetry = legacyRetry.State(info.PID)
			}
			list = append(list, info)
		}
		// Prune dead PIDs from titleCache.
		titleMu.Lock()
		for pid := range titleCache {
			if !livePIDs[pid] {
				delete(titleCache, pid)
				delete(titleCacheAt, pid)
			}
		}
		titleMu.Unlock()

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(list)
	})

	mux.HandleFunc("/api/sessions/open-terminal", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		handleOpenSessionInDesktopTerminal(w, r, listLiveSessions, openSessionInDesktopTerminal)
	})

	var agyMgr *agyManager

	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		pidNum, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		if pidNum > 0 && isAStudioVirtualPID(uint32(pidNum)) {
			http.Error(w, "AStudio remote sessions do not attach to a local PTY terminal", http.StatusBadRequest)
			return
		}
		readOnly := r.URL.Query().Get("readonly") == "1"
		noSnap := r.URL.Query().Get("nosnap") == "1"
		lastSeq, _ := strconv.ParseUint(r.URL.Query().Get("last_seq"), 10, 64)
		snapKB, _ := strconv.Atoi(r.URL.Query().Get("snap_kb"))
		maxSnapBytes := 0
		if snapKB > 0 {
			if snapKB < 16 {
				snapKB = 16
			} else if snapKB > 8192 {
				snapKB = 8192
			}
			maxSnapBytes = snapKB * 1024
		}

		sessions := listLiveSessions()
		var chosen *liveSession
		for i := range sessions {
			if int(sessions[i].Info.PID) == pidNum {
				chosen = &sessions[i]
				break
			}
		}
		if chosen == nil && len(sessions) > 0 && pidNum == 0 {
			chosen = &sessions[0]
		}
		if chosen == nil {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}

		ws, err := upgradeWebSocket(w, r)
		if err != nil {
			return
		}
		defer ws.Close()
		ws.SetReadIdleTimeout(70 * time.Second)

		bconn, err := net.DialTimeout("tcp", chosen.File.Addr, 3*time.Second)
		if err != nil {
			_ = ws.WriteFrame(wsOpText, []byte(`{"type":"error","message":"failed to connect broker"}`))
			return
		}
		defer bconn.Close()

		authPayload, _ := json.Marshal(authRequest{
			Token:         chosen.File.Token,
			ReadOnly:      readOnly,
			NoSnap:        noSnap,
			MaxSnapBytes:  maxSnapBytes,
			LastSeq:       lastSeq,
			ResyncCapable: true,
			Client:        "web",
		})
		if err := writeFrame(bconn, msgAuth, authPayload); err != nil {
			return
		}
		bbr := bufio.NewReaderSize(bconn, 64*1024)
		ftyp, fpay, err := readFrame(bbr)
		if err != nil || ftyp != msgAuthOK {
			return
		}
		var authInfo SessionInfo
		_ = json.Unmarshal(fpay, &authInfo)
		brokerRetryCapable := authInfo.AutoRetryCapable
		brokerSnapLimitCapable := authInfo.SnapLimitCapable
		if !authInfo.AltMouseCapable && authInfo.ChildPID > 0 && hasMouseCapableTUIInTree(authInfo.ChildPID) {
			authInfo.AltMouseCapable = true
			if patched, merr := json.Marshal(authInfo); merr == nil {
				fpay = patched
			}
		}
		_ = ws.WriteFrame(wsOpText, append([]byte(`{"type":"info","data":`), append(fpay, '}')...))
		isRemoteClient := isRemoteOrMobileClient(r)
		if !readOnly && isRemoteClient && agyMgr != nil && agyMgr.authPrompts != nil {
			agyMgr.authPrompts.TouchMobileActivity()
		}

		sendRetryStateWS := func(st AutoRetryState) {
			msg, merr := json.Marshal(map[string]any{
				"type": "retry_state",
				"pid":  chosen.Info.PID,
				"data": st,
			})
			if merr == nil {
				_ = ws.WriteFrame(wsOpText, msg)
			}
		}

		var bWriteMu sync.Mutex
		sendBroker := func(t byte, p []byte) error {
			bWriteMu.Lock()
			defer bWriteMu.Unlock()
			return writeFrame(bconn, t, p)
		}

		done := make(chan struct{})
		var once sync.Once
		stop := func() {
			once.Do(func() {
				close(done)
				_ = bconn.Close()
				_ = ws.Close()
			})
		}

		if !brokerRetryCapable {
			legacyRetry.ensureGuard(*chosen)
			retryCh, curRetry, unsubRetry := legacyRetry.Subscribe(chosen.Info.PID)
			if curRetry.Active() {
				sendRetryStateWS(curRetry)
			}
			go func() {
				defer unsubRetry()
				for {
					select {
					case <-done:
						return
					case st := <-retryCh:
						sendRetryStateWS(st)
					}
				}
			}()
		}

		// Keepalive ping every 20s so Tailscale Serve / mobile NAT does not drop idle WebSockets.
		go func() {
			ticker := time.NewTicker(20 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					if err := ws.WriteFrame(wsOpPing, []byte("ka")); err != nil {
						stop()
						return
					}
					if err := sendBroker(msgPing, []byte("ka")); err != nil {
						stop()
						return
					}
				}
			}
		}()

		// Broker -> WebSocket binary output + live OSC title sync + auto-retry state + web hyperlink sanitizer + real-time seq sync.
		seqTracker := newWebSeqTracker(authInfo.CurrentSeq, 200*time.Millisecond)
		emitSeqWS := func(seq uint64) error {
			msg, merr := json.Marshal(map[string]any{
				"type":     "seq",
				"last_seq": seq,
			})
			if merr != nil {
				return nil
			}
			return ws.WriteFrame(wsOpText, msg)
		}
		go func() {
			ticker := time.NewTicker(200 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					if seq, due := seqTracker.FlushDue(); due {
						if err := emitSeqWS(seq); err != nil {
							stop()
							return
						}
					}
				}
			}
		}()

		go func() {
			defer stop()
			var osc oscStateTracker
			var linkSan webLinkSanitizer
			lastTitle := ""

			emitTitle := func() {
				if curTitle, _ := osc.State(); curTitle != "" && curTitle != lastTitle {
					lastTitle = curTitle
					setCachedTitle(chosen.Info.PID, curTitle)
					msg, _ := json.Marshal(map[string]any{
						"type":  "title",
						"pid":   chosen.Info.PID,
						"title": curTitle,
					})
					_ = ws.WriteFrame(wsOpText, msg)
				}
			}

			writeSanitizedOut := func(raw []byte) error {
				clean := linkSan.Filter(raw)
				if len(clean) == 0 {
					return nil
				}
				const wsChunk = 64 * 1024
				for off := 0; off < len(clean); off += wsChunk {
					end := off + wsChunk
					if end > len(clean) {
						end = len(clean)
					}
					if err := ws.WriteFrame(wsOpBinary, clean[off:end]); err != nil {
						return err
					}
				}
				return nil
			}

			// When a client requests a bounded snapshot (e.g. mobile snap_kb=256) from an
			// already-running legacy broker that ignores MaxSnapBytes, collect the initial
			// snapshot up to a ping/pong barrier and tail-trim it before sending over WS.
			// New brokers (SnapLimitCapable) already cap snapshots at source and skip this entirely.
			if !noSnap && maxSnapBytes > 0 && !brokerSnapLimitCapable {
				const snapBarrier = "snap_end"
				const maxCollectBytes = 9 * 1024 * 1024
				var snapBuf []byte
				var snapRawBytes int
				var pendingRetry []byte
				if err := sendBroker(msgPing, []byte(snapBarrier)); err == nil {
					for {
						// Only apply the short barrier deadline at clean frame boundaries via Peek(1)
						// so a timeout can NEVER desync the TCP frame stream mid-frame.
						_ = bconn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
						if _, perr := bbr.Peek(1); perr != nil {
							if ne, ok := perr.(net.Error); ok && ne.Timeout() {
								break
							}
							return
						}
						_ = bconn.SetReadDeadline(time.Now().Add(3 * time.Second))
						t, p, err := readFrame(bbr)
						if err != nil {
							return
						}
						switch t {
						case msgPong:
							if string(p) == snapBarrier {
								goto snapDone
							}
						case msgOut:
							if len(p) > 0 {
								osc.Feed(p)
								snapRawBytes += len(p)
								snapBuf = append(snapBuf, p...)
								if len(snapBuf) >= maxCollectBytes {
									goto snapDone
								}
							}
						case msgRetryState:
							if len(p) > 0 {
								pendingRetry = p
							}
						}
					}
				snapDone:
					_ = bconn.SetReadDeadline(time.Time{})
				}
				emitTitle()
				if len(snapBuf) > 0 {
					if len(snapBuf) > maxSnapBytes+64 {
						snapBuf = trimVTSnapshotTail(snapBuf, maxSnapBytes)
					}
					if err := writeSanitizedOut(snapBuf); err != nil {
						return
					}
				}
				// W1-P1-SEQ: Advance seq strictly AFTER writeSanitizedOut finishes so the 200ms
				// background ticker never races ahead of snapshot output and single-frame snapshots
				// always emit their initial seq cleanly.
				if err := commitLegacySnapshotSeq(seqTracker, snapRawBytes, emitSeqWS); err != nil {
					return
				}
				if len(pendingRetry) > 0 {
					var st AutoRetryState
					if json.Unmarshal(pendingRetry, &st) == nil {
						sendRetryStateWS(st)
					}
				}
			}

			for {
				t, p, err := readFrame(bbr)
				if err != nil {
					return
				}
				if t == msgOut && len(p) > 0 {
					osc.Feed(p)
					emitTitle()
					if err := writeSanitizedOut(p); err != nil {
						return
					}
					if seq, shouldEmit := seqTracker.Advance(len(p)); shouldEmit {
						if err := emitSeqWS(seq); err != nil {
							return
						}
					}
				} else if t == msgResync && len(p) >= 8 {
					seq := binary.BigEndian.Uint64(p[:8])
					vtRaw := p[8:]
					if len(vtRaw) > 0 {
						osc.Feed(vtRaw)
						emitTitle()
					}
					clean := linkSan.Filter(vtRaw)
					seqTracker.SetResync(seq)
					resyncMsg, merr := buildWSResyncFrameJSON(seq, clean)
					if merr == nil {
						if err := ws.WriteFrame(wsOpText, resyncMsg); err != nil {
							return
						}
					}
				} else if t == msgRetryState && len(p) > 0 {
					var st AutoRetryState
					if json.Unmarshal(p, &st) == nil {
						sendRetryStateWS(st)
					}
				} else if t == msgSizeNotify && len(p) == 4 {
					szMsg, merr := json.Marshal(map[string]any{
						"type": "size",
						"pid":  chosen.Info.PID,
						"cols": binary.BigEndian.Uint16(p[0:2]),
						"rows": binary.BigEndian.Uint16(p[2:4]),
					})
					if merr == nil {
						_ = ws.WriteFrame(wsOpText, szMsg)
					}
				}
			}
		}()

		// WebSocket -> Broker input/control.
		wsReadOnly := readOnly
		resetSniffer := newTermResetSniffer()
		for {
			op, data, err := ws.ReadFrame()
			if err != nil {
				break
			}
			if op == wsOpBinary {
				if len(data) > 0 {
					if !wsReadOnly {
						if isRemoteClient && agyMgr != nil && agyMgr.authPrompts != nil {
							agyMgr.authPrompts.TouchMobileActivity()
						}
						if !brokerRetryCapable {
							legacyRetry.OnUserInput(chosen.Info.PID, data)
						}
						if resetSniffer.Feed(data) && agyMgr != nil {
							agyMgr.markTabCleared(chosen.Info.PID)
						}
					}
					if err := sendBroker(msgIn, data); err != nil {
						break
					}
				}
			} else if op == wsOpText {
				var ctrl struct {
					Type  string `json:"type"`
					Cols  uint16 `json:"cols"`
					Rows  uint16 `json:"rows"`
					Value bool   `json:"value"`
					Force bool   `json:"force"`
				}
				if json.Unmarshal(data, &ctrl) == nil {
					switch ctrl.Type {
					case "resize":
						// Protect desktop terminal layout by default: readonly clients can never resize,
						// and only headless sessions or explicit user opt-in ("force": true) may resize host PTY.
						if !wsReadOnly && (authInfo.Headless || ctrl.Force) && ctrl.Cols > 0 && ctrl.Rows > 0 {
							cols, rows := clampTerminalSizeU16(ctrl.Cols, ctrl.Rows)
							var b [4]byte
							binary.BigEndian.PutUint16(b[0:2], cols)
							binary.BigEndian.PutUint16(b[2:4], rows)
							if !brokerRetryCapable {
								legacyRetry.OnResize(chosen.Info.PID, int(cols), int(rows))
							}
							_ = sendBroker(msgResize, b[:])
						}
					case "restore_size":
						_ = sendBroker(msgRestoreSize, nil)
					case "readonly":
						wsReadOnly = ctrl.Value
						var flag byte
						if ctrl.Value {
							flag = 1
						}
						_ = sendBroker(msgSetMode, []byte{flag})
					case "retry_cancel":
						if !wsReadOnly {
							if brokerRetryCapable {
								_ = sendBroker(msgRetryCtrl, []byte("cancel"))
							} else {
								legacyRetry.Cancel(chosen.Info.PID)
							}
						}
					case "retry_now":
						if !wsReadOnly {
							if brokerRetryCapable {
								_ = sendBroker(msgRetryCtrl, []byte("retry_now"))
							} else {
								legacyRetry.RetryNow(chosen.Info.PID)
							}
						}
					}
				}
			}
		}
		stop()
	})

	fedUINonces := newFedUINonceManager()
	if strings.TrimSpace(token) != "" {
		fedUINonces.SetWebToken(token)
	}
	registerWebPageRoutesWithNonce(mux, checkAuth, fedUINonces)

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	agyMgr = registerAgyChatRoutes(rootCtx, mux, checkAuth, getCachedTitle)
	if agyMgr != nil {
		agyMgr.SetUINonces(fedUINonces)
	}
	voiceMgr := newVoiceConciergeManager(voiceCfg, agyMgr, getCachedTitle)
	voiceMgr.SetConfigPath(voiceFlags.ConfigPath)
	voiceMgr.EnableAutoAgentRouting()
	voiceMgr.SetLocalLoopbackURL(fmt.Sprintf("http://127.0.0.1:%d", port))
	defer voiceMgr.CloseAllSubagentBridges()
	voiceMgr.registerRoutes(mux, checkAuth)
	startAutoUpdateLoop(rootCtx)

	var addrs []string
	if explicitBind != "" {
		addrs = append(addrs, net.JoinHostPort(strings.Trim(explicitBind, "[]"), strconv.Itoa(port)))
	} else if allowLAN {
		// Explicit --allow-lan without --bind listens on all IPv4 interfaces (loopback + LAN + Tailscale);
		// remote access remains strictly gated by isTrustedRequestWithLAN (loopback / RFC1918 / verified Tailscale).
		addrs = append(addrs, fmt.Sprintf("0.0.0.0:%d", port))
	} else {
		addrs = append(addrs, fmt.Sprintf("127.0.0.1:%d", port))
		if tsIP := detectTailscaleIPv4(); tsIP != "" {
			addrs = append(addrs, fmt.Sprintf("%s:%d", tsIP, port))
		}
	}

	var listeners []net.Listener
	var boundAddrs []string
	for _, a := range addrs {
		ln, err := net.Listen("tcp", a)
		if err != nil {
			fmt.Fprintf(os.Stderr, "监听 %s 失败: %v\n", a, err)
			continue
		}
		listeners = append(listeners, newLimitedListener(ln, maxWebHTTPConns))
		boundAddrs = append(boundAddrs, a)
	}
	if len(listeners) == 0 {
		fmt.Fprintln(os.Stderr, "没有任何地址监听成功，退出。")
		// Only record as a wrapper crash if no other healthy web daemon is already holding the port.
		if existing, running := readRunningWebDaemonInfo(); !running || existing.PID == uint32(os.Getpid()) {
			_, _ = recordRuntimeCrashAndMaybeRollback("web", "all listeners failed to bind")
		} else {
			unregisterCurrentBootPID()
		}
		return 1
	}

	{
		var listenPorts []uint16
		for _, ln := range listeners {
			if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 && tcpAddr.Port < 65536 {
				listenPorts = append(listenPorts, uint16(tcpAddr.Port))
			}
		}
		if port > 0 && port < 65536 {
			listenPorts = append(listenPorts, uint16(port))
		}
		if agyMgr != nil && agyMgr.authPrompts != nil {
			agyMgr.authPrompts.SetListenPorts(listenPorts)
		}
		if voiceMgr != nil {
			voiceMgr.SetBlockedLoopbackPorts(listenPorts...)
		}
	}

	// Write PID/URL/identity info strictly AFTER net.Listen succeeds so updaters can verify
	// role & proc_start_nano (anti-PID-reuse) and probe /api/health immediately.
	myPID := os.Getpid()
	webInfo := map[string]any{
		"pid":             myPID,
		"role":            "web-daemon",
		"proc_start_nano": webDaemonStartNano,
		"port":            port,
		"addrs":           boundAddrs,
		"token":           token,
		"no_auth":         noAuth,
		"allow_lan":       allowLAN,
		"args":            args,
		"version":         currentVersion(),
	}
	webJSONPath := filepath.Join(stateRootDir(), "web.json")
	if b, err := json.MarshalIndent(webInfo, "", "  "); err == nil {
		_ = atomicWriteFile(webJSONPath, b)
	}
	defer func() {
		if raw, err := os.ReadFile(webJSONPath); err == nil {
			var cur struct {
				PID int `json:"pid"`
			}
			if json.Unmarshal(raw, &cur) == nil && cur.PID == myPID {
				_ = os.Remove(webJSONPath)
			}
		}
	}()

	fmt.Printf("iFlyTerm %s Web 服务已启动：\n", currentVersion())
	// Confirm upgrade trial healthy once web server stays alive past trialConfirmDelay.
	go func() {
		select {
		case <-rootCtx.Done():
			return
		case <-time.After(trialConfirmDelay):
			confirmCurrentVersionHealthy()
		}
	}()
	effectiveNoAuth := noAuth || token == ""
	urls := buildWebAccessURLs(webURLBuildOpts{
		Addrs:    boundAddrs,
		Port:     port,
		Token:    token,
		NoAuth:   effectiveNoAuth,
		AllowLAN: allowLAN,
		NoToken:  true,
	})
	printWebAccessURLs(os.Stdout, urls, webURLPrintOpts{
		NoAuth:        effectiveNoAuth,
		RedactedToken: !effectiveNoAuth,
		ShowTermHint:  true,
	})

	securedHandler := withSecurityHeaders(mux)
	baseCtxFn := func(net.Listener) context.Context { return rootCtx }
	srv := &http.Server{
		Handler:           securedHandler,
		BaseContext:       baseCtxFn,
		ReadHeaderTimeout: 10 * time.Second,
	}

	var relayHTTP *http.Server
	var fedHTTP *http.Server
	var fedMgr *FedManager
	var fedExec *ExistingTabExecutor
	var adminSrv *RelayAdminServer
	if relayMgr != nil {
		// Initialize physically isolated Cross-Host Agent Federation manager & HTTP server.
		cfgProvider := func() (RelayConfig, bool) {
			st := relayMgr.Status()
			c, _ := loadRelayConfig()
			if st.RelayURL != "" {
				c.RelayURL = st.RelayURL
			}
			c.Enabled = st.Enabled
			return c, st.Connected
		}
		var fmErr error
		fedMgr, fmErr = NewFedManager(FedManagerOptions{
			Identity:    relayMgr.Identity(),
			Privacy:     NewEgressPrivacyGateway(loadLocalTokensForPrivacyGateway(token, "")...),
			CfgProvider: cfgProvider,
		})
		if fmErr != nil {
			fmt.Fprintf(os.Stderr, "[fed] 初始化跨主机联邦管理器失败: %v\n", fmErr)
		} else {
			fedExec = NewExistingTabExecutor(agyMgr, fedMgr, getCachedTitle)
			fedMgr.SetExecutor(fedExec)
			fedMgr.SetSessionResolver(fedExec.ResolveCanonicalSessionKey)
			fedMgr.SetOnlineNodesProvider(relayMgr.OnlineNodesSnapshot)
			agyMgr.SetFederation(fedMgr, fedExec)
			relayMgr.SetFedManager(fedMgr)
			registerFedControlRoutes(mux, fedMgr, fedExec, relayMgr, checkAuth, fedUINonces, token, noAuth)

			fedHTTP = fedMgr.NewFedHTTPServer()
			fedHTTP.BaseContext = baseCtxFn
			defer fedMgr.Stop()
		}

		relayHTTP = &http.Server{
			Handler:           wrapRelayInternalHandler(relayMgr, securedHandler),
			BaseContext:       baseCtxFn,
			ConnContext:       InjectRelayConnContext,
			ReadHeaderTimeout: 10 * time.Second,
			MaxHeaderBytes:    64 * 1024,
		}
		go func() {
			_ = relayHTTP.Serve(relayMgr.Listener())
		}()

		var admErr error
		adminSrv, admErr = startRelayAdminServerWithFed(relayMgr, fedMgr, fedExec, stopSignals)
		if admErr != nil {
			fmt.Fprintf(os.Stderr, "[relay] 启动本地管理面失败: %v\n", admErr)
		} else {
			if fedMgr != nil && adminSrv != nil && len(adminSrv.token) >= 12 {
				fedMgr.Privacy().AddLocalTokens(adminSrv.token)
			}
			defer adminSrv.Close()
		}
		if fedHTTP != nil && fedMgr != nil {
			go func() {
				_ = fedHTTP.Serve(fedMgr.FedListener())
			}()
		}

		cfg, _ := loadRelayConfig()
		if cliRelayURL != "" {
			cfg.Enabled = true
			cfg.RelayURL = cliRelayURL
		}
		if cliRelayTokenFile != "" {
			if tok, err := readFirstTokenFromFile(cliRelayTokenFile); err == nil && tok != "" {
				cfg.RelayToken = tok
			}
		} else if cfg.RelayToken == "" {
			if envTok := strings.TrimSpace(os.Getenv("IFLYTERM_RELAY_TOKEN")); envTok != "" {
				cfg.RelayToken = envTok
			} else if envTok := strings.TrimSpace(os.Getenv("TAILTERM_RELAY_TOKEN")); envTok != "" {
				cfg.RelayToken = envTok
			}
		}
		if cfg.Enabled && cfg.RelayURL != "" {
			relayMgr.StartOrReload(cfg)
			fmt.Printf("  公网加密中转(E2EE): %s (node=%s)\n", cfg.RelayURL, relayMgr.Identity().NodeID)
		}
		defer relayMgr.Stop()
	}

	errCh := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(l net.Listener) {
			errCh <- srv.Serve(l)
		}(ln)
	}

	select {
	case <-rootCtx.Done():
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(shutCtx)
		if relayHTTP != nil {
			_ = relayHTTP.Shutdown(shutCtx)
		}
		if fedHTTP != nil {
			_ = fedHTTP.Shutdown(shutCtx)
		}
		shutCancel()
		return 0
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "Web 服务异常退出: %v\n", err)
			_, _ = recordRuntimeCrashAndMaybeRollback("web", "http serve: "+err.Error())
			return 1
		}
		return 0
	}
}

const webIndexHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
<title>iFlyTerm 终端</title>
<link rel="icon" href="/favicon.ico" type="image/svg+xml">
<link rel="stylesheet" href="/assets/xterm/xterm.css">
<style>
  :root {
    --bg: #0c0c0c;
    --tabbar-bg: #191b22;
    --tab-bg: #222631;
    --tab-hover: #2b3040;
    --tab-active: #0c0c0c;
    --bar-bg: #14161c;
    --border: #2b303d;
    --fg: #e6edf3;
    --muted: #8b949e;
    --accent: #38bdf8;
    --green: #3fb950;
  }
  * { box-sizing: border-box; }
  html, body {
    margin: 0; padding: 0; height: 100%;
    background: var(--bg); color: var(--fg);
    font-family: "Segoe UI", "Microsoft YaHei", "PingFang SC", system-ui, -apple-system, sans-serif;
    overflow: hidden;
  }
  body { display: flex; flex-direction: column; }

  /* Sleek dark scrollbar (VS Code / Windows Terminal style) */
  * {
    scrollbar-width: thin;
    scrollbar-color: rgba(255, 255, 255, 0.22) transparent;
  }
  ::-webkit-scrollbar { width: 8px; height: 8px; }
  ::-webkit-scrollbar-track { background: transparent; }
  ::-webkit-scrollbar-corner { background: transparent; }
  ::-webkit-scrollbar-thumb {
    background: rgba(255, 255, 255, 0.18);
    border-radius: 999px;
    border: 2px solid transparent;
    background-clip: content-box;
  }
  ::-webkit-scrollbar-thumb:hover {
    background: rgba(255, 255, 255, 0.36);
    border: 2px solid transparent;
    background-clip: content-box;
  }
  ::-webkit-scrollbar-button { display: none; width: 0; height: 0; }

  /* Windows Terminal style Tab Bar */
  .tabbar {
    display: flex; align-items: flex-end; gap: 3px;
    flex-shrink: 0;
    background: var(--tabbar-bg);
    padding: 5px 8px 0 8px;
    border-bottom: 1px solid var(--border);
    overflow-x: auto;
    overflow-y: hidden;
    scrollbar-width: none;
    user-select: none;
  }
  .tabbar::-webkit-scrollbar { height: 0; width: 0; }
  .tab {
    display: flex; align-items: center; gap: 6px;
    max-width: 240px; min-width: 96px;
    padding: 7px 11px;
    background: var(--tab-bg);
    color: var(--muted);
    border: 1px solid transparent;
    border-bottom: none;
    border-radius: 7px 7px 0 0;
    cursor: pointer; font-size: 12.5px;
    flex-shrink: 0;
    transition: background 0.12s, color 0.12s;
  }
  .tab:hover { background: var(--tab-hover); color: var(--fg); }
  .tab.active {
    background: var(--tab-active);
    color: #fff;
    border-color: var(--border);
    box-shadow: inset 0 2px 0 var(--accent);
  }
  .tab .dot {
    width: 7px; height: 7px; border-radius: 50%;
    background: #555e70; flex-shrink: 0;
  }
  .tab.active .dot { background: var(--green); box-shadow: 0 0 6px rgba(63,185,80,0.65); }
  .tab.retry-counting .dot { background: #f0b429; box-shadow: 0 0 7px rgba(240,180,41,0.85); }
  .tab.retry-exhausted .dot { background: #f85149; box-shadow: 0 0 6px rgba(248,81,73,0.75); }
  .tab .title {
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1;
  }
  .tab .close {
    display: flex; align-items: center; justify-content: center;
    width: 18px; height: 18px; border-radius: 4px;
    font-size: 13px; line-height: 1; color: var(--muted);
    flex-shrink: 0; opacity: 0.65;
  }
  .tab .close:hover { background: rgba(248, 81, 73, 0.22); color: #ff7b72; opacity: 1; }
  .tab-add {
    display: flex; align-items: center; justify-content: center;
    width: 30px; height: 30px; margin: 0 2px 3px 4px;
    background: transparent; color: var(--fg);
    border: 1px solid transparent; border-radius: 6px;
    font-size: 18px; line-height: 1; cursor: pointer; flex-shrink: 0;
  }
  .tab-add:hover { background: var(--tab-hover); border-color: var(--border); }
  .tab-add:disabled { opacity: 0.45; cursor: wait; }

  /* Mobile Compact Dropdown Tab Switcher (replaces horizontal tab bar on phone screens) */
  .mobile-tabbar {
    display: none;
    align-items: center;
    gap: 6px;
    padding: 5px 8px;
    background: var(--tabbar-bg);
    border-bottom: 1px solid var(--border);
    flex-shrink: 0;
  }
  .mobile-tabbar select {
    flex: 1;
    min-width: 0;
    height: 36px;
    background: var(--tab-bg);
    color: var(--fg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0 8px;
    font-size: 13px;
  }
  .mobile-tabbar button {
    width: 36px;
    height: 36px;
    flex-shrink: 0;
    display: flex;
    align-items: center;
    justify-content: center;
    background: var(--tab-bg);
    color: var(--fg);
    border: 1px solid var(--border);
    border-radius: 6px;
    font-size: 16px;
    line-height: 1;
  }
  .toolbar button:focus-visible,
  .keyrow button:focus-visible,
  .mobile-tabbar button:focus-visible,
  .mobile-tabbar select:focus-visible,
  .tabbar button:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }
  .mobile-tabbar button.close-btn:hover { background: rgba(248, 81, 73, 0.22); color: #ff7b72; }
  body.mobile-mode .tabbar { display: none; }
  body.mobile-mode .mobile-tabbar { display: flex; }
  body.mobile-mode .toolbar {
    flex-wrap: nowrap;
    justify-content: flex-start;
    overflow-x: auto;
    -webkit-overflow-scrolling: touch;
    scrollbar-width: none;
    gap: 5px;
    padding: 4px 10px;
  }
  body.mobile-mode .toolbar::-webkit-scrollbar { height: 0; width: 0; }
  body.mobile-mode .toolbar .meta,
  body.mobile-mode .toolbar .spacer { display: none; }
  body.mobile-mode .toolbar button {
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    white-space: nowrap;
  }
  body.mobile-mode #status { flex-shrink: 0; white-space: nowrap; }
  body.embed-mode #btnChatMode,
  body.embed-mode #remoteWebPill,
  body.embed-mode #btnRemoteLogout { display: none !important; }
  body.native-chrome .tabbar,
  body.native-chrome .mobile-tabbar,
  body.native-chrome .toolbar,
  body.native-chrome .mobilebar { display: none !important; }
  .toolbar .tb-svg {
    width: 13px; height: 13px; vertical-align: -2px; margin-right: 3px;
    fill: none; stroke: currentColor; stroke-width: 1.9;
    stroke-linecap: round; stroke-linejoin: round;
  }

  /* Remote Web Gateway toolbar pill, logout button & overlays */
  .remote-pill {
    display: inline-flex; align-items: center; gap: 4px;
    height: 24px; padding: 0 8px;
    border-radius: 999px; font-size: 11.5px; font-weight: 600;
    border: 1px solid transparent; white-space: nowrap; flex-shrink: 0;
  }
  .remote-pill.hidden, .remote-logout-btn.hidden, .remote-overlay.hidden { display: none !important; }
  .remote-pill.temp {
    color: #FBBF24;
    background: rgba(245, 158, 11, 0.16);
    border-color: rgba(245, 158, 11, 0.42);
  }
  .remote-pill.trusted {
    color: #38BDF8;
    background: rgba(56, 189, 248, 0.14);
    border-color: rgba(56, 189, 248, 0.38);
  }
  .remote-pill .rw-dot {
    width: 6px; height: 6px; border-radius: 50%;
    background: currentColor; flex-shrink: 0;
  }
  .toolbar button.remote-logout-btn {
    color: #f87171;
    background: rgba(248, 113, 113, 0.10);
    border: 1px solid rgba(248, 113, 113, 0.55);
    border-radius: 5px;
    font-weight: 600;
    white-space: nowrap;
  }
  .toolbar button.remote-logout-btn:hover {
    background: rgba(248, 113, 113, 0.22);
    border-color: #f87171;
  }
  .toolbar button.remote-logout-btn:focus-visible,
  .remote-dialog-actions button:focus-visible,
  .retry-banner button:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }
  @media (max-width: 640px) {
    .remote-pill .rw-label { display: none; }
    .remote-pill { padding: 0 7px; }
  }
  .remote-overlay {
    position: fixed; inset: 0; z-index: 95;
    display: flex; align-items: center; justify-content: center;
    padding: 16px;
    background: rgba(9, 12, 18, 0.74);
    backdrop-filter: blur(4px);
    -webkit-backdrop-filter: blur(4px);
  }
  .remote-dialog {
    width: 100%; max-width: 380px;
    background: #161b22; color: var(--fg);
    border: 1px solid var(--border); border-radius: 14px;
    padding: 20px; box-shadow: 0 12px 32px rgba(0, 0, 0, 0.55);
  }
  .remote-dialog h3 { margin: 0 0 8px; font-size: 16px; font-weight: 700; color: #f0f4f8; }
  .remote-dialog p { margin: 0 0 16px; font-size: 13px; line-height: 1.55; color: #94a3b8; }
  .remote-dialog-actions { display: flex; justify-content: flex-end; gap: 8px; }
  .remote-dialog-actions button {
    min-height: 38px; padding: 0 14px; border-radius: 8px;
    font-size: 13px; font-weight: 600;
    border: 1px solid var(--border); background: #212633; color: var(--fg);
  }
  .remote-dialog-actions button.primary {
    width: 100%; background: #2563eb; border-color: #2563eb; color: #fff;
  }
  .remote-dialog-actions button.primary:hover { background: #1d4ed8; }
  .remote-dialog-actions button.danger {
    background: #dc2626; border-color: #dc2626; color: #fff;
  }
  .remote-dialog-actions button.danger:hover { background: #b91c1c; }
  .remote-dialog-actions button:disabled { opacity: 0.6; cursor: wait; }

  /* Compact Action Toolbar */
  .toolbar {
    display: flex; flex-wrap: wrap; align-items: center; gap: 6px;
    padding: 4px 8px;
    background: var(--bar-bg);
    border-bottom: 1px solid #1f232e;
    font-size: 12px;
  }
  .toolbar .meta {
    color: var(--muted); font-family: "Cascadia Mono", Consolas, monospace;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    max-width: 45vw;
  }
  .toolbar .spacer { flex: 1; }
  .toolbar button, .mobilebar button, .mobilebar input {
    background: #212633; color: var(--fg);
    border: 1px solid var(--border); border-radius: 5px;
    padding: 3px 8px; font-size: 12px;
  }
  button { cursor: pointer; }
  button:hover { background: #2c3345; }
  button.active { background: #0c4a6e; border-color: var(--accent); color: #fff; }
  #status {
    font-size: 12px; color: var(--muted);
    padding: 2px 7px; border-radius: 999px;
    background: #1d222e; cursor: pointer;
  }
  #status.ok { color: #3fb950; }
  #status.warn { color: #f0b429; }
  #status.err { color: #f85149; }

  /* Auto-Retry Countdown Banner */
  .retry-banner {
    display: flex; align-items: center; gap: 8px;
    padding: 5px 10px;
    font-size: 12px;
    background: rgba(240, 180, 41, 0.14);
    border-bottom: 1px solid rgba(240, 180, 41, 0.4);
    color: #f8d477;
    flex-shrink: 0;
  }
  .retry-banner.hidden { display: none; }
  .retry-banner.retrying {
    background: rgba(56, 189, 248, 0.14);
    border-bottom-color: rgba(56, 189, 248, 0.4);
    color: #93ddff;
  }
  .retry-banner.exhausted {
    background: rgba(248, 81, 73, 0.14);
    border-bottom-color: rgba(248, 81, 73, 0.45);
    color: #ffa198;
  }
  .retry-banner .retry-text { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .retry-banner button {
    background: rgba(255, 255, 255, 0.08);
    color: inherit;
    border: 1px solid currentColor;
    border-radius: 4px;
    padding: 2px 8px;
    font-size: 11.5px;
    flex-shrink: 0;
  }
  .retry-banner button:hover { background: rgba(255, 255, 255, 0.18); }
  @media (max-width: 767px) {
    .mobile-tabbar select { min-height: 44px; height: 44px; }
    .mobile-tabbar button { min-width: 44px; min-height: 44px; width: 44px; height: 44px; }
    .toolbar { flex-wrap: nowrap; justify-content: flex-start; overflow-x: auto; }
    .toolbar button { min-height: 44px; min-width: 44px; padding: 6px 10px; white-space: nowrap; }
    .toolbar button.remote-logout-btn { min-height: 44px; min-width: 44px; padding: 8px 12px; }
    .remote-dialog-actions button { min-height: 44px; min-width: 44px; padding: 8px 14px; }
    .retry-banner { flex-wrap: wrap; row-gap: 6px; padding: 8px 10px; }
    .retry-banner .retry-text { flex: 1 1 200px; white-space: normal; overflow: visible; text-overflow: clip; line-height: 1.45; }
    .retry-banner button { min-height: 44px; min-width: 44px; padding: 8px 12px; }
  }

  /* Terminal Container + Crisp Underline & Font Fixes */
  #termWrap {
    flex: 1; min-height: 0;
    position: relative; background: var(--bg);
    overflow: hidden;
  }
  /* Use visibility:hidden instead of display:none so xterm.js keeps valid layout/scrollHeight in background tabs */
  .term-pane {
    position: absolute;
    inset: 4px 6px 4px 6px;
    overflow: hidden;
    visibility: hidden;
    pointer-events: none;
    z-index: 0;
  }
  .term-pane.active {
    visibility: visible;
    pointer-events: auto;
    z-index: 1;
  }
  .term-pane.host-locked {
    overflow-x: auto;
    overflow-y: auto;
    -webkit-overflow-scrolling: touch;
    overscroll-behavior: contain;
    scrollbar-width: thin;
  }
  .xterm { height: 100%; touch-action: none; }
  .term-pane.host-locked .xterm {
    position: relative;
    width: fit-content;
    min-width: 100%;
    height: fit-content;
    min-height: 100%;
  }
  .xterm-viewport {
    background-color: var(--bg) !important;
    overflow-y: auto !important;
    overscroll-behavior: contain;
  }
  .term-pane.touch-scrolling .xterm-screen {
    will-change: transform;
  }
  .xterm-rows {
    -webkit-font-smoothing: antialiased;
    -moz-osx-font-smoothing: grayscale;
    font-variant-ligatures: none;
  }
  /* xterm.js 5.5 hardcodes underlineStyle=5 (dashed) for all OSC 8 links; force crisp solid underline */
  .xterm-underline-1,
  .xterm-underline-5 {
    text-decoration-line: underline !important;
    text-decoration-style: solid !important;
    text-decoration-skip-ink: none !important;
    text-underline-offset: 2px;
    text-decoration-thickness: 1px;
  }
  .xterm-underline-4 { text-decoration-style: dotted !important; }

  /* Floating Scroll-to-Bottom Button (matches Chat mode bottom-right circular FAB) */
  #btnBottom {
    position: absolute;
    right: 20px;
    bottom: 14px;
    z-index: 20;
    width: 40px;
    height: 40px;
    padding: 0;
    border-radius: 50%;
    display: flex;
    align-items: center;
    justify-content: center;
    background: rgba(30, 38, 52, 0.92);
    color: #e8eef5;
    border: 1px solid rgba(148, 163, 184, 0.28);
    box-shadow: 0 4px 12px rgba(0, 0, 0, 0.45);
    backdrop-filter: blur(6px);
    -webkit-backdrop-filter: blur(6px);
    visibility: hidden;
    opacity: 0;
    pointer-events: none;
    transform: translateY(8px) scale(0.92);
    transition: opacity 0.16s ease, transform 0.16s ease, background 0.12s ease, visibility 0s linear 0.16s;
    touch-action: manipulation;
  }
  body.mobile-mode #btnBottom { right: 14px; }
  #btnBottom.active {
    background: rgba(30, 38, 52, 0.94);
    border-color: rgba(148, 163, 184, 0.36);
    color: #f0f4f8;
    visibility: visible;
    opacity: 1;
    pointer-events: auto;
    transform: translateY(0) scale(1);
    transition: opacity 0.16s ease, transform 0.16s ease, background 0.12s ease, visibility 0s linear 0s;
  }
  #btnBottom.active.idle-dim {
    opacity: 0.28;
    transition: opacity 0.4s ease, transform 0.16s ease, background 0.12s ease, visibility 0s linear 0s;
  }
  @media (hover: hover) {
    #btnBottom.active:hover {
      opacity: 1;
      background: rgba(42, 54, 74, 0.96);
      border-color: rgba(56, 189, 248, 0.55);
      transition: opacity 0.14s ease, transform 0.16s ease, background 0.12s ease, visibility 0s linear 0s;
    }
  }
  #btnBottom.active:focus-visible {
    opacity: 1;
    background: rgba(42, 54, 74, 0.96);
    border-color: rgba(56, 189, 248, 0.55);
    transition: opacity 0.14s ease, transform 0.16s ease, background 0.12s ease, visibility 0s linear 0s;
  }
  #btnBottom.active:active {
    opacity: 1;
    transform: translateY(0) scale(0.93);
  }
  #btnBottom svg {
    width: 20px;
    height: 20px;
    fill: currentColor;
    pointer-events: none;
  }

  /* Mobile Quick Bar (collapsible on desktop, 44dp swipeable sticky aux bar) */
  .mobilebar {
    display: flex; flex-direction: column; gap: 5px;
    padding: 5px 8px calc(6px + env(safe-area-inset-bottom, 0px));
    background: var(--tabbar-bg);
    border-top: 1px solid var(--border);
    flex-shrink: 0;
  }
  .mobilebar.hidden { display: none; }
  .keyrow-wrap {
    position: relative;
    overflow: hidden;
  }
  .keyrow-wrap::before,
  .keyrow-wrap::after {
    content: "";
    position: absolute;
    top: 0; bottom: 0;
    width: 16px;
    pointer-events: none;
    z-index: 2;
  }
  .keyrow-wrap::before {
    left: 0;
    background: linear-gradient(to right, var(--tabbar-bg), transparent);
  }
  .keyrow-wrap::after {
    right: 0;
    background: linear-gradient(to left, var(--tabbar-bg), transparent);
  }
  .keyrow {
    display: flex; align-items: center; gap: 5px;
    min-height: 44px;
    padding: 2px 6px;
    overflow-x: auto;
    -webkit-overflow-scrolling: touch;
    scrollbar-width: none;
    scroll-snap-type: x proximity;
  }
  .keyrow::-webkit-scrollbar { height: 0; width: 0; }
  .keyrow button {
    flex: 0 0 auto;
    min-height: 36px; min-width: 36px;
    padding: 5px 11px;
    border-radius: 7px;
    font-family: "Cascadia Mono", Consolas, monospace;
    font-size: 12px;
    touch-action: manipulation;
    scroll-snap-align: start;
    transition: background 0.12s, border-color 0.12s, color 0.12s;
  }
  body.mobile-mode .keyrow button {
    min-height: 44px; min-width: 44px;
  }
  .keyrow button.mod-once {
    background: rgba(56, 189, 248, 0.22);
    border-color: #38bdf8;
    color: #e0f2fe;
  }
  .keyrow button.mod-locked {
    background: #0369a1;
    border-color: #38bdf8;
    color: #ffffff;
    box-shadow: 0 0 0 1px rgba(56, 189, 248, 0.55);
  }
  .imerow { display: flex; gap: 6px; }
  .imerow input { flex: 1; min-width: 0; padding: 5px 8px; }
</style>
</head>
<body>
  <div class="tabbar" id="tabbar">
    <button class="tab-add" id="btnNewTab" title="在后台新建终端会话（不激活电脑终端窗口）">+</button>
  </div>
  <div class="mobile-tabbar" id="mobileTabbar">
    <select id="mobileTabSelect" aria-label="切换终端标签"></select>
    <button id="btnMobileNewTab" title="新建终端标签">+</button>
    <button id="btnMobileCloseTab" class="close-btn" title="关闭当前标签">×</button>
  </div>
  <div class="toolbar">
    <button id="btnChatMode" title="切换到对话模式"><svg class="tb-svg" viewBox="0 0 24 24" aria-hidden="true"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>对话</button>
    <span class="meta" id="metaInfo">加载会话中...</span>
    <span class="spacer"></span>
    <span id="remoteWebPill" class="remote-pill hidden" title="中转网页模式"></span>
    <button id="btnRemoteLogout" class="remote-logout-btn hidden" title="退出中转网页登录">退出</button>
    <span id="status">未连接</span>
    <button id="btnRefresh" title="刷新标签列表">刷新</button>
    <button id="btnRO" title="切换只读/交互">交互中</button>
    <button id="btnOpenDesktop" class="hidden" title="在电脑桌面终端（Windows Terminal）打开新标签并实时附着查看此后台会话（关闭标签不中断后台会话）"><svg class="tb-svg" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="3" width="20" height="14" rx="2"/><path d="M8 21h8M12 17v4"/></svg>桌面显示</button>
    <button id="btnFitMode" title="默认锁定电脑原始宽度防止电脑端布局错乱，点击可切换适配本屏">电脑宽</button>
    <button id="btnFontDec" title="缩小字号">A-</button>
    <button id="btnFontInc" title="放大字号">A+</button>
    <button id="btnRefit" title="重绘并重新适配当前终端画面">重绘</button>
    <button id="btnToggleKeys" title="显示/隐藏底部快捷按键条">键盘条</button>
  </div>
  <div id="retryBanner" class="retry-banner hidden">
    <span class="retry-text" id="retryText"></span>
    <button id="btnRetryNow">立即重试</button>
    <button id="btnRetryCancel">取消</button>
    <button id="btnRetryDisable" title="关闭全局失败自动发“继续”">关闭自动重试</button>
  </div>
  <div id="termWrap">
    <button id="btnBottom" type="button" title="回到底部" aria-label="回到底部">
      <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20,12l-1.41,-1.41L13,16.17V4h-2v12.17l-5.58,-5.59L4,12l8,8 8,-8z"/></svg>
    </button>
  </div>
  <div class="mobilebar" id="mobilebar">
    <div class="keyrow-wrap">
      <div class="keyrow" id="auxKeyRow" role="toolbar" aria-label="终端快捷按键">
        <button type="button" data-mod="ctrl" title="单击组合下一键自动释放，双击锁定">Ctrl</button>
        <button type="button" data-mod="alt" title="单击组合下一键自动释放，双击锁定">Alt</button>
        <button type="button" data-seq="&#x1b;">Esc</button>
        <button type="button" data-seq="&#x09;">Tab</button>
        <button type="button" data-seq="&#x1b;[A" aria-label="上">↑</button>
        <button type="button" data-seq="&#x1b;[B" aria-label="下">↓</button>
        <button type="button" data-seq="&#x1b;[D" aria-label="左">←</button>
        <button type="button" data-seq="&#x1b;[C" aria-label="右">→</button>
        <button type="button" data-seq="&#x1b;[5~">PgUp</button>
        <button type="button" data-seq="&#x1b;[6~">PgDn</button>
        <button type="button" data-seq="&#x1b;[H">Home</button>
        <button type="button" data-seq="&#x1b;[F">End</button>
        <button type="button" data-action="paste" title="粘贴剪贴板内容到终端">粘贴</button>
        <button type="button" data-seq="/">/</button>
        <button type="button" data-seq="-">-</button>
        <button type="button" data-seq="|">|</button>
        <button type="button" data-seq="&#x0d;">Enter</button>
      </div>
    </div>
    <div class="imerow">
      <input id="imeInput" type="text" placeholder="手机中文/长指令输入，回车发送..." autocomplete="off">
      <button id="btnSendText">发送</button>
      <button id="btnSendLine">发送+回车</button>
    </div>
  </div>
  <div id="remoteConfirmOverlay" class="remote-overlay hidden" role="alertdialog" aria-modal="true" aria-labelledby="remoteConfirmTitle" aria-describedby="remoteConfirmMsg">
    <div class="remote-dialog" tabindex="-1">
      <h3 id="remoteConfirmTitle">退出中转网页登录？</h3>
      <p id="remoteConfirmMsg">退出将立即断开中转连接，并自动清理本浏览器上的缓存、Cookie 与本地存储。</p>
      <div class="remote-dialog-actions">
        <button type="button" id="btnRemoteConfirmCancel">取消</button>
        <button type="button" id="btnRemoteConfirmOk" class="danger">确认退出并清理</button>
      </div>
    </div>
  </div>
  <div id="remoteExpiredOverlay" class="remote-overlay hidden" role="alertdialog" aria-modal="true" aria-labelledby="remoteExpiredTitle" aria-describedby="remoteExpiredDesc">
    <div class="remote-dialog" style="text-align:center" tabindex="-1">
      <h3 id="remoteExpiredTitle">中转网页登录已失效</h3>
      <p id="remoteExpiredDesc">当前会话可能已过期、长时间无操作自动登出，或已在手机/电脑端下线。本浏览器缓存与凭证已清理。</p>
      <div class="remote-dialog-actions">
        <button type="button" id="btnRemoteExpiredLogin" class="primary">返回扫码登录</button>
      </div>
    </div>
  </div>
<script src="/assets/xterm/xterm.js"></script>
<script src="/assets/xterm/addon-fit.js"></script>
<script src="/assets/xterm/addon-webgl.js"></script>
<script>
const tabbar = document.getElementById('tabbar');
const btnNewTab = document.getElementById('btnNewTab');
const mobileTabSelect = document.getElementById('mobileTabSelect');
const btnMobileNewTab = document.getElementById('btnMobileNewTab');
const btnMobileCloseTab = document.getElementById('btnMobileCloseTab');
const metaInfo = document.getElementById('metaInfo');
const statusEl = document.getElementById('status');
const btnRO = document.getElementById('btnRO');
const btnOpenDesktop = document.getElementById('btnOpenDesktop');
const btnFitMode = document.getElementById('btnFitMode');
const desktopTerminalSupported = {{DESKTOP_OPEN_SUPPORTED}};
const btnBottom = document.getElementById('btnBottom');
const btnToggleKeys = document.getElementById('btnToggleKeys');
const btnChatMode = document.getElementById('btnChatMode');
const mobilebar = document.getElementById('mobilebar');
const imeInput = document.getElementById('imeInput');
const retryBanner = document.getElementById('retryBanner');
const retryText = document.getElementById('retryText');
const btnRetryNow = document.getElementById('btnRetryNow');
const btnRetryCancel = document.getElementById('btnRetryCancel');
const btnRetryDisable = document.getElementById('btnRetryDisable');
const remoteWebPill = document.getElementById('remoteWebPill');
const btnRemoteLogout = document.getElementById('btnRemoteLogout');
const remoteConfirmOverlay = document.getElementById('remoteConfirmOverlay');
const remoteConfirmMsg = document.getElementById('remoteConfirmMsg');
const btnRemoteConfirmCancel = document.getElementById('btnRemoteConfirmCancel');
const btnRemoteConfirmOk = document.getElementById('btnRemoteConfirmOk');
const remoteExpiredOverlay = document.getElementById('remoteExpiredOverlay');
const btnRemoteExpiredLogin = document.getElementById('btnRemoteExpiredLogin');

// Remote Web Gateway thin adapter (zero DOM impact in local direct mode)
let remoteWebSession = null;
let remoteOffline503 = false;
let remoteExpired = false;
let remoteLogoutInFlight = false;
let remoteProbePromise = null;
let wsHeartbeatTimer = null;
let sessionsPollTimer = null;

function readRemoteWebCsrf() {
  const parts = String(document.cookie || '').split(';');
  for (let i = 0; i < parts.length; i++) {
    const item = parts[i].trim();
    if (!item.startsWith('__Host-ift_web_csrf=')) continue;
    const raw = item.slice('__Host-ift_web_csrf='.length).trim();
    try { return decodeURIComponent(raw); } catch { return raw; }
  }
  return '';
}

async function remoteFetch(url, opts = {}) {
  const method = String((opts && opts.method) || 'GET').toUpperCase();
  const headers = Object.assign({}, (opts && opts.headers) || {});
  if (method === 'POST' || method === 'PUT' || method === 'DELETE' || method === 'PATCH') {
    const csrf = readRemoteWebCsrf();
    if (csrf && !headers['X-IFlyTerm-CSRF']) {
      headers['X-IFlyTerm-CSRF'] = csrf;
    }
  }
  const res = await fetch(url, Object.assign({ credentials: 'same-origin' }, opts, { headers }));
  if (remoteWebSession && !String(url).startsWith('/_web/')) {
    if (res.status === 401) {
      handleRemoteExpired401();
    } else if (res.status === 503) {
      setRemoteOffline503(true);
    } else if (res.ok && remoteOffline503) {
      setRemoteOffline503(false);
    }
  }
  return res;
}

function formatRemoteRemShort(expSec) {
  const rem = Math.floor((Number(expSec || 0) * 1000 - Date.now()) / 1000);
  if (!Number.isFinite(rem) || rem <= 0) return '即将到期';
  const mins = Math.floor(rem / 60);
  if (mins < 60) return mins + 'm';
  const hrs = Math.floor(mins / 60);
  const m = mins % 60;
  return m > 0 ? (hrs + 'h ' + m + 'm') : (hrs + 'h');
}

function renderRemoteWebToolbar() {
  if (!remoteWebPill || !btnRemoteLogout) return;
  if (!remoteWebSession) {
    remoteWebPill.classList.add('hidden');
    btnRemoteLogout.classList.add('hidden');
    return;
  }
  const isTemp = Boolean(remoteWebSession.isTemp);
  remoteWebPill.className = 'remote-pill ' + (isTemp ? 'temp' : 'trusted');
  remoteWebPill.innerHTML = '<span class="rw-dot"></span><span class="rw-label">' + (isTemp ? '临时网页' : '中转网页') + '</span>';
  remoteWebPill.title = (isTemp ? '临时公用电脑模式' : '信任个人电脑模式')
    + ' · 目标 ' + remoteWebSession.pcName
    + ' · 剩余 ' + formatRemoteRemShort(remoteWebSession.expiresAt);
  btnRemoteLogout.classList.remove('hidden');
}

function setRemoteOffline503(offline) {
  if (!remoteWebSession || remoteExpired) return;
  const next = Boolean(offline);
  if (remoteOffline503 === next) return;
  remoteOffline503 = next;
  updateRetryBanner();
}

function handleRemoteExpired401() {
  if (remoteExpired) return;
  remoteExpired = true;
  remoteOffline503 = false;
  if (wsHeartbeatTimer) { clearInterval(wsHeartbeatTimer); wsHeartbeatTimer = null; }
  if (sessionsPollTimer) { clearInterval(sessionsPollTimer); sessionsPollTimer = null; }
  for (const p of tabPanes.values()) {
    if (p.reconnectTimer) { clearTimeout(p.reconnectTimer); p.reconnectTimer = null; }
    if (p.ws) { try { p.ws.onclose = null; p.ws.close(); } catch {} p.ws = null; }
  }
  if (remoteConfirmOverlay) remoteConfirmOverlay.classList.add('hidden');
  updateRetryBanner();
  if (remoteExpiredOverlay) {
    remoteExpiredOverlay.classList.remove('hidden');
    if (btnRemoteExpiredLogin) btnRemoteExpiredLogin.focus();
  } else {
    location.replace('/_web/login?reason=expired');
  }
}

function probeRemoteWebSessionTerminal() {
  if (remoteProbePromise) return remoteProbePromise;
  remoteProbePromise = (async () => {
    try {
      const res = await fetch('/_web/api/session', { method: 'GET', credentials: 'same-origin', cache: 'no-store' });
      if (res.status === 401) {
        if (remoteWebSession) handleRemoteExpired401();
        return 401;
      }
      if (!res.ok) return res.status;
      const data = await res.json().catch(() => null);
      if (!data || data.ok !== true) return 0;
      if (data.remote === false) return 200;
      const rawMode = String(data.mode || '').trim().toLowerCase();
      if (rawMode === 'local') return 200;
      const isKnownRemoteMode = rawMode === 'temp' || rawMode === 'trust' || rawMode === 'trusted';
      if (data.remote !== true && !isKnownRemoteMode) return 200;
      if (data.remote === true && !isKnownRemoteMode && typeof data.session_cookie_only !== 'boolean') return 200;
      const isTemp = typeof data.session_cookie_only === 'boolean'
        ? data.session_cookie_only
        : (rawMode === 'temp');
      remoteWebSession = {
        pcName: String(data.pc_name || '').trim() || '目标电脑',
        isTemp,
        expiresAt: Number(data.expires_at || 0),
        gatewayHost: String(data.gateway_host || '').trim()
      };
      renderRemoteWebToolbar();
      updateFitModeButton();
      return 200;
    } catch {
      return 0;
    } finally {
      remoteProbePromise = null;
    }
  })();
  return remoteProbePromise;
}

let remoteConfirmPrevFocus = null;
function closeRemoteConfirmDialog(restoreBtnFocus) {
  if (remoteLogoutInFlight) return;
  if (remoteConfirmOverlay) remoteConfirmOverlay.classList.add('hidden');
  const prev = remoteConfirmPrevFocus;
  remoteConfirmPrevFocus = null;
  if (restoreBtnFocus && prev && typeof prev.focus === 'function' && prev.isConnected) {
    prev.focus();
  } else {
    focusActiveTerm();
  }
}

if (btnRemoteExpiredLogin) {
  btnRemoteExpiredLogin.onclick = () => { location.replace('/_web/login?reason=expired'); };
}
if (btnRemoteLogout) {
  btnRemoteLogout.onclick = () => {
    remoteConfirmPrevFocus = btnRemoteLogout;
    if (!remoteWebSession || remoteLogoutInFlight || !remoteConfirmOverlay) return;
    if (remoteConfirmMsg) {
      remoteConfirmMsg.textContent = '退出将立即断开与「' + remoteWebSession.pcName + '」的中转连接，并自动清理本浏览器上的缓存、Cookie 与本地存储。';
    }
    remoteConfirmOverlay.classList.remove('hidden');
    if (btnRemoteConfirmCancel) btnRemoteConfirmCancel.focus();
  };
}
if (btnRemoteConfirmCancel) {
  btnRemoteConfirmCancel.onclick = () => closeRemoteConfirmDialog(true);
}
if (remoteConfirmOverlay) {
  remoteConfirmOverlay.onclick = e => {
    if (e.target === remoteConfirmOverlay) closeRemoteConfirmDialog(false);
  };
}
window.addEventListener('keydown', e => {
  if (remoteExpiredOverlay && !remoteExpiredOverlay.classList.contains('hidden')) {
    if (e.key === 'Tab' || e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      if (btnRemoteExpiredLogin) btnRemoteExpiredLogin.focus();
    }
    return;
  }
  if (remoteConfirmOverlay && !remoteConfirmOverlay.classList.contains('hidden')) {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      if (!remoteLogoutInFlight) closeRemoteConfirmDialog(true);
      return;
    }
    if (e.key === 'Tab') {
      const dialog = remoteConfirmOverlay.querySelector('.remote-dialog');
      const btns = [btnRemoteConfirmCancel, btnRemoteConfirmOk].filter(b => b && !b.disabled);
      if (btns.length === 0) {
        e.preventDefault();
        if (dialog) dialog.focus();
        return;
      }
      const first = btns[0];
      const last = btns[btns.length - 1];
      if (e.shiftKey) {
        if (document.activeElement === first || !remoteConfirmOverlay.contains(document.activeElement)) {
          e.preventDefault();
          last.focus();
        }
      } else {
        if (document.activeElement === last || !remoteConfirmOverlay.contains(document.activeElement)) {
          e.preventDefault();
          first.focus();
        }
      }
    }
  }
}, true);
if (btnRemoteConfirmOk) {
  btnRemoteConfirmOk.onclick = async () => {
    if (remoteLogoutInFlight) return;
    remoteLogoutInFlight = true;
    btnRemoteConfirmOk.disabled = true;
    btnRemoteConfirmOk.textContent = '正在退出...';
    if (btnRemoteConfirmCancel) btnRemoteConfirmCancel.disabled = true;
    const dlg = remoteConfirmOverlay ? remoteConfirmOverlay.querySelector('.remote-dialog') : null;
    if (dlg) dlg.focus();
    try {
      const res = await remoteFetch('/_web/api/logout', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}'
      });
      let alreadyEnded = false;
      if (!res.ok) {
        let errCode = '';
        try {
          const errData = await res.json();
          errCode = String((errData && errData.code) || '').toLowerCase();
        } catch {}
        if (res.status === 401 || (res.status === 403 && errCode === 'csrf_failed')) {
          alreadyEnded = true;
        } else {
          throw new Error('HTTP ' + res.status);
        }
      }
      if (res.ok || alreadyEnded) {
        remoteExpired = true;
        if (wsHeartbeatTimer) { clearInterval(wsHeartbeatTimer); wsHeartbeatTimer = null; }
        if (sessionsPollTimer) { clearInterval(sessionsPollTimer); sessionsPollTimer = null; }
        for (const p of tabPanes.values()) {
          if (p.reconnectTimer) { clearTimeout(p.reconnectTimer); p.reconnectTimer = null; }
          if (p.ws) { try { p.ws.onclose = null; p.ws.close(); } catch {} p.ws = null; }
        }
        location.replace('/_web/login?reason=logged_out');
      }
    } catch (err) {
      remoteLogoutInFlight = false;
      btnRemoteConfirmOk.disabled = false;
      btnRemoteConfirmOk.textContent = '确认退出并清理';
      if (btnRemoteConfirmCancel) btnRemoteConfirmCancel.disabled = false;
      setStatus('退出失败: ' + ((err && err.message) || '网络异常'), 'err');
    }
  };
}

const urlParams = new URLSearchParams(location.search);
const initialPidParam = urlParams.get('pid') || '';
const isEmbedded = urlParams.get('embed') === '1';
const isNativeChrome = urlParams.get('native_chrome') === '1';
if (isEmbedded) {
  document.body.classList.add('embed-mode');
}
if (isNativeChrome) {
  document.body.classList.add('native-chrome');
}
if (btnChatMode) {
  btnChatMode.onclick = () => {
    btnChatMode.blur();
    if (typeof window.wtMirrorRelease === 'function') window.wtMirrorRelease();
    const pid = currentPid || initialPidParam;
    location.href = pid ? ('/?pid=' + encodeURIComponent(String(pid))) : '/';
  };
}
const isMobile = isEmbedded || isNativeChrome || window.innerWidth < 720;
function syncMobileLayoutClass() {
  document.body.classList.toggle('mobile-mode', isEmbedded || isNativeChrome || window.innerWidth < 720);
}
syncMobileLayoutClass();
if (!isMobile || isNativeChrome) {
  mobilebar.classList.add('hidden');
} else {
  btnToggleKeys.classList.add('active');
}

const termWrap = document.getElementById('termWrap');

const LS_TERM_FONT_SIZE = 'ifly_term_font_size_v1';
function loadPersistedFontSize() {
  try {
    const raw = Number(localStorage.getItem(LS_TERM_FONT_SIZE));
    if (Number.isFinite(raw) && raw >= 7 && raw <= 24) return Math.round(raw);
  } catch {}
  return isEmbedded ? 11 : (isMobile ? 12 : 14);
}
let fontSize = loadPersistedFontSize();
function setTermFontSize(nextPx, { persist = true, debounceMs = 0 } = {}) {
  const clamped = Math.max(7, Math.min(24, Math.round(Number(nextPx) || fontSize)));
  if (clamped === fontSize) return fontSize;
  fontSize = clamped;
  if (persist) {
    try { localStorage.setItem(LS_TERM_FONT_SIZE, String(fontSize)); } catch {}
  }
  for (const p of tabPanes.values()) {
    p.term.options.fontSize = fontSize;
  }
  if (debounceMs > 0) {
    applyResize(false, 1500, debounceMs);
  } else {
    applyResize(false);
  }
  return fontSize;
}
function refitActivePane() {
  const p = activePane();
  if (!p) return false;
  try {
    // Clear any stuck DEC 2026 synchronized-output state locally before full canvas refresh.
    p.term.write('\x1b[?2026l\x1b[0m');
  } catch {}
  applyResize(true, 1500, 0);
  try { p.term.refresh(0, Math.max(0, p.term.rows - 1)); } catch {}
  return true;
}
window.__iflyTermSetFontSize = px => setTermFontSize(px, { persist: true, debounceMs: 0 });
window.__iflyTermRefit = () => refitActivePane();

// Sticky Ctrl/Alt modifier state: 0=off, 1=once (auto-release), 2=locked
const stickyMods = { ctrl: 0, alt: 0 };
const stickyLastTap = { ctrl: 0, alt: 0 };
function normalizeStickyLevel(v) {
  if (v === true) return 1;
  if (v === false || v === null || v === undefined || v === '') return 0;
  if (typeof v === 'string') {
    const s = v.trim().toLowerCase();
    if (s === 'off' || s === '0' || s === 'false' || s === 'none') return 0;
    if (s === 'armed' || s === 'once' || s === '1' || s === 'true') return 1;
    if (s === 'locked' || s === 'lock' || s === '2') return 2;
  }
  const n = Math.trunc(Number(v));
  return n >= 2 ? 2 : (n === 1 ? 1 : 0);
}
function syncStickyModButtons() {
  document.querySelectorAll('.keyrow button[data-mod]').forEach(btn => {
    const mod = btn.dataset.mod;
    const st = stickyMods[mod] || 0;
    btn.classList.toggle('mod-once', st === 1);
    btn.classList.toggle('mod-locked', st === 2);
    btn.setAttribute('aria-pressed', st > 0 ? 'true' : 'false');
  });
}
window.__iflyTermSetStickyMods = function(ctrl, alt) {
  stickyMods.ctrl = normalizeStickyLevel(ctrl);
  stickyMods.alt = normalizeStickyLevel(alt);
  syncStickyModButtons();
};
function clearOneShotStickyMods() {
  let changed = false;
  if (stickyMods.ctrl === 1) { stickyMods.ctrl = 0; changed = true; }
  if (stickyMods.alt === 1) { stickyMods.alt = 0; changed = true; }
  if (changed) {
    syncStickyModButtons();
    try { window.AndroidTermBridge && window.AndroidTermBridge.onStickyConsumed && window.AndroidTermBridge.onStickyConsumed(); } catch(_) {}
  }
}
function applyStickyModifiers(str) {
  const ctrlOn = stickyMods.ctrl > 0;
  const altOn = stickyMods.alt > 0;
  if (!ctrlOn && !altOn) return str;
  let out = String(str || '');
  if (!out) return out;
  // CSI cursor / nav keys (e.g. \x1b[A, \x1b[5~, \x1b[H)
  const modCode = 1 + (altOn ? 2 : 0) + (ctrlOn ? 4 : 0);
  if (/^\x1b\[([ABCDHF])$/.test(out)) {
    out = '\x1b[1;' + modCode + out.slice(2);
  } else if (/^\x1b\[(\d+)~$/.test(out)) {
    out = out.slice(0, -1) + ';' + modCode + '~';
  } else if (out.length === 1) {
    let ch = out;
    if (ctrlOn) {
      const code = ch.charCodeAt(0);
      if ((code >= 65 && code <= 90) || (code >= 97 && code <= 122)) {
        ch = String.fromCharCode(code & 0x1f);
      } else if (ch === '@' || ch === ' ') {
        ch = '\x00';
      } else if (ch === '[') {
        ch = '\x1b';
      } else if (ch === '\\') {
        ch = '\x1c';
      } else if (ch === ']') {
        ch = '\x1d';
      } else if (ch === '^') {
        ch = '\x1e';
      } else if (ch === '_') {
        ch = '\x1f';
      } else if (ch === '?') {
        ch = '\x7f';
      }
    }
    out = altOn ? ('\x1b' + ch) : ch;
  } else if (altOn && !out.startsWith('\x1b')) {
    out = '\x1b' + out;
  }
  clearOneShotStickyMods();
  return out;
}
const termTheme = {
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

let sessions = [];
let currentPid = null;
let readOnly = false;
const liveTitles = {};
const retryStates = {}; // pid -> AutoRetryState
const altMouseCapableByPid = {}; // pid -> bool (Windows ConPTY alt-screen mouse-aware TUI)
const tabPanes = new Map(); // pid -> { pid, el, term, fitAddon, ws, reconnectTimer, reconnectAttempt, missedPolls, hasLoaded, statusText, statusKind }
const enc = new TextEncoder();

// LRU-bounded WebGL renderer manager (1 context on mobile, up to 4 on desktop).
// Automatically falls back to DomRenderer if WebGL2 is unavailable or context is lost.
const maxWebglPanes = isMobile ? 1 : 4;
const webglLru = [];
function detachPaneWebgl(pane) {
  if (!pane) return;
  const idx = webglLru.indexOf(pane);
  if (idx >= 0) webglLru.splice(idx, 1);
  if (pane.webglAddon) {
    const addon = pane.webglAddon;
    pane.webglAddon = null;
    try { addon.dispose(); } catch {}
  }
}
function ensurePaneWebgl(pane) {
  if (!pane || pane.webglDisabled || document.hidden || typeof WebglAddon === 'undefined' || !WebglAddon.WebglAddon) return;
  if (tabPanes.get(pane.pid) !== pane || String(currentPid) !== pane.pid) return;
  if (pane.webglAddon) {
    const idx = webglLru.indexOf(pane);
    if (idx >= 0) { webglLru.splice(idx, 1); webglLru.push(pane); }
    return;
  }
  while (webglLru.length >= maxWebglPanes) {
    const victim = webglLru.shift();
    if (victim && victim !== pane) {
      detachPaneWebgl(victim);
    }
  }
  let addon = null;
  try {
    addon = new WebglAddon.WebglAddon();
    addon.onContextLoss(() => {
      if (pane.webglAddon === addon) {
        pane.webglLossCount = (pane.webglLossCount || 0) + 1;
        if (pane.webglLossCount >= 3) {
          pane.webglDisabled = true;
        }
        detachPaneWebgl(pane);
      }
    });
    pane.term.loadAddon(addon);
    pane.webglAddon = addon;
    webglLru.push(pane);
  } catch {
    if (addon) {
      try { addon.dispose(); } catch {}
    }
    pane.webglDisabled = true;
  }
}

let bottomFabIdleTimer = null;
function armBottomFabFadeTimer() {
  if (bottomFabIdleTimer) clearTimeout(bottomFabIdleTimer);
  bottomFabIdleTimer = setTimeout(() => {
    bottomFabIdleTimer = null;
    if (btnBottom.classList.contains('active')) {
      btnBottom.classList.add('idle-dim');
    }
  }, 1800);
}
function setBottomFabVisible(visible, armIdleFade = true, wakeIfAlreadyActive = true) {
  if (!visible) {
    if (bottomFabIdleTimer) { clearTimeout(bottomFabIdleTimer); bottomFabIdleTimer = null; }
    btnBottom.classList.remove('active', 'idle-dim');
    return;
  }
  const wasActive = btnBottom.classList.contains('active');
  btnBottom.classList.add('active');
  if (!wakeIfAlreadyActive && wasActive) {
    if (armIdleFade && !btnBottom.classList.contains('idle-dim') && !bottomFabIdleTimer) {
      armBottomFabFadeTimer();
    }
    return;
  }
  btnBottom.classList.remove('idle-dim');
  if (bottomFabIdleTimer) { clearTimeout(bottomFabIdleTimer); bottomFabIdleTimer = null; }
  if (armIdleFade) {
    armBottomFabFadeTimer();
  }
}
function keepBottomFabAwake(armIdleFade = false) {
  if (btnBottom.classList.contains('active')) {
    setBottomFabVisible(true, armIdleFade);
  }
}

function updateRetryBanner() {
  const pid = currentPid ? String(currentPid) : '';
  const st = pid ? retryStates[pid] : null;
  const wasHidden = retryBanner.classList.contains('hidden');
  if (remoteOffline503 && remoteWebSession && !remoteExpired) {
    retryBanner.className = 'retry-banner counting';
    retryText.textContent = '目标电脑「' + remoteWebSession.pcName + '」暂时离线或正在重连（每 5 秒自动重连 · 登录态已保留，不会退出）';
    btnRetryNow.style.display = '';
    btnRetryNow.textContent = '立即重试';
    btnRetryCancel.style.display = 'none';
    if (btnRetryDisable) btnRetryDisable.style.display = 'none';
    if (wasHidden) scheduleResize();
    return;
  }
  btnRetryCancel.style.display = '';
  if (btnRetryDisable) btnRetryDisable.style.display = '';
  const pActive = activePane();
  if (!st || !st.status || st.status === 'idle') {
    if (pActive && pActive.reconnectAttempt > 0 && (!pActive.ws || pActive.ws.readyState !== WebSocket.OPEN)) {
      retryBanner.className = 'retry-banner retrying';
      retryText.textContent = '终端连接已断开，正在自动重连（第 ' + pActive.reconnectAttempt + ' 次）...';
      btnRetryNow.style.display = '';
      btnRetryNow.textContent = '立即重连';
      btnRetryCancel.style.display = 'none';
      if (btnRetryDisable) btnRetryDisable.style.display = 'none';
      if (wasHidden) scheduleResize();
      return;
    }
    retryBanner.className = 'retry-banner hidden';
    if (!wasHidden) scheduleResize();
    return;
  }
  const maxA = st.max_attempts || 5;
  const att = st.attempt || 1;
  if (st.status === 'counting') {
    retryBanner.className = 'retry-banner counting';
    retryText.textContent = '检测到 agy 请求失败，将在 ' + (st.remaining_sec || 0) + 's 后自动重试（第 ' + att + '/' + maxA + ' 次，按键可取消）';
    btnRetryNow.style.display = '';
    btnRetryNow.textContent = '立即重试';
    btnRetryCancel.textContent = '取消';
  } else if (st.status === 'retrying') {
    retryBanner.className = 'retry-banner retrying';
    retryText.textContent = '↻ 已发送第 ' + att + '/' + maxA + ' 次自动重试指令，等待 agy 响应...';
    btnRetryNow.style.display = 'none';
    btnRetryCancel.textContent = '隐藏';
  } else if (st.status === 'exhausted') {
    retryBanner.className = 'retry-banner exhausted';
    retryText.textContent = 'agy 请求连续失败，自动重试 ' + att + '/' + maxA + ' 次仍未恢复，已停止自动重试';
    btnRetryNow.style.display = '';
    btnRetryNow.textContent = '手动再试';
    btnRetryCancel.textContent = '关闭';
  } else {
    retryBanner.className = 'retry-banner hidden';
  }
  const isHidden = retryBanner.classList.contains('hidden');
  if (wasHidden !== isHidden) scheduleResize();
}

function applyRetryState(pid, st) {
  pid = String(pid);
  if (!st || !st.status || st.status === 'idle') {
    delete retryStates[pid];
  } else {
    retryStates[pid] = st;
  }
  if (String(currentPid) === pid) {
    updateRetryBanner();
  }
  renderTabs();
}

function activePane() {
  return currentPid ? tabPanes.get(String(currentPid)) || null : null;
}

function focusActiveTerm() {
  const p = activePane();
  if (p) p.term.focus();
}

function setPaneStatus(pane, text, kind = '') {
  pane.statusText = text;
  pane.statusKind = kind;
  if (String(currentPid) === pane.pid) {
    statusEl.textContent = text;
    statusEl.className = kind;
  }
}

function setStatus(text, kind = '') {
  statusEl.textContent = text;
  statusEl.className = kind;
}

function sendBytes(bytes, targetPane = null) {
  const p = targetPane || activePane();
  if (!p) return false;
  if (readOnly) {
    setPaneStatus(p, '只读中（点「只读中」恢复输入）', 'warn');
    return false;
  }
  if (!p.ws || p.ws.readyState !== WebSocket.OPEN) {
    setPaneStatus(p, '连接已断开，正在重连...', 'warn');
    if (!p.ws || p.ws.readyState === WebSocket.CLOSED) {
      connectPane(p, p.hasLoaded);
    }
    return false;
  }
  try {
    p.ws.send(bytes);
    return true;
  } catch {
    setPaneStatus(p, '发送失败，正在重连...', 'err');
    connectPane(p, p.hasLoaded);
    return false;
  }
}

function getOrCreatePane(pid) {
  pid = String(pid);
  if (tabPanes.has(pid)) return tabPanes.get(pid);

  const el = document.createElement('div');
  el.className = 'term-pane';
  termWrap.appendChild(el);

  const term = new Terminal({
    fontFamily: "'Cascadia Mono', 'Cascadia Code', 'JetBrains Mono', 'Consolas', 'Sarasa Mono SC', 'Microsoft YaHei', 'PingFang SC', 'Noto Sans Mono CJK SC', monospace",
    fontSize,
    lineHeight: 1.15,
    fontWeight: '400',
    fontWeightBold: '600',
    cursorBlink: true,
    scrollback: 10000,
    scrollOnUserInput: true,
    scrollSensitivity: 3,
    fastScrollSensitivity: 8,
    theme: termTheme
  });
  const fitAddon = new FitAddon.FitAddon();
  term.loadAddon(fitAddon);
  term.open(el);

  const initSess = sessions.find(x => String(x.pid) === pid);
  const pane = {
    pid,
    el,
    term,
    fitAddon,
    ws: null,
    reconnectTimer: null,
    reconnectAttempt: 0,
    missedPolls: 0,
    hasLoaded: false,
    everLoaded: false,
    infoReceived: false,
    hostHeadless: !!(initSess && initSess.headless),
    hostCols: (initSess && initSess.cols > 0) ? initSess.cols : 0,
    hostRows: (initSess && initSess.rows > 0) ? initSess.rows : 0,
    fitLocalWidth: null, // null=auto (false for desktop tabs to protect PC layout, true for headless)
    userFitPref: null, // preserves explicit user choice (true/false) across reconnects
    lastSeq: 0, // tracks latest protocol sequence number for lossless reconnect / resync
    followBottom: true,
    isResizing: false,
    isAutoScrolling: false,
    stickBottomUntil: 0,
    resizeGuardTimer: null,
    resizeUnlockRaf: null,
    autoScrollUnlockRaf: null,
    stickScrollTimer: null,
    stickScrollTimer2: null,
    stickScrollRaf: null,
    ptyResizeTimer: null,
    lastTouchDragEndAt: 0,
    lastCols: 0,
    lastRows: 0,
    webglAddon: null,
    webglDisabled: false,
    webglLossCount: 0,
    statusText: '连接中...',
    statusKind: 'warn'
  };

  const vpEl = el.querySelector('.xterm-viewport');
  const screenEl = el.querySelector('.xterm-screen');

  const getCellMetrics = () => {
    const core = term._core;
    const dims = core && core._renderService && core._renderService.dimensions;
    const cellCss = dims && dims.css && dims.css.cell;
    let rowH = (cellCss && cellCss.height > 1) ? cellCss.height : 0;
    let colW = (cellCss && cellCss.width > 1) ? cellCss.width : 0;
    if (!(rowH > 1) && screenEl && term.rows > 0) {
      rowH = screenEl.clientHeight / term.rows;
    }
    if (!(colW > 1) && screenEl && term.cols > 0) {
      colW = screenEl.clientWidth / term.cols;
    }
    if (!(rowH > 1) || !Number.isFinite(rowH)) rowH = Math.max(10, fontSize * 1.15);
    if (!(colW > 1) || !Number.isFinite(colW)) colW = Math.max(6, fontSize * 0.6);
    return { rowH, colW };
  };

  const clientPointToCell = (clientX, clientY) => {
    const target = screenEl || el;
    const rect = target.getBoundingClientRect();
    const { rowH, colW } = getCellMetrics();
    const safeX = Number.isFinite(clientX) ? clientX : rect.left;
    const safeY = Number.isFinite(clientY) ? clientY : rect.top;
    const col = Math.max(1, Math.min(term.cols || 80, Math.floor((safeX - rect.left) / colW) + 1));
    const row = Math.max(1, Math.min(term.rows || 24, Math.floor((safeY - rect.top) / rowH) + 1));
    return { col, row };
  };

  const mouseTuiImageRe = /^(pi|agy|antigravity|claude|codex|opencode|gemini|node|bun|deno)(\.exe)?$/i;
  const shouldUseSgrWheelForPane = () => {
    if (term.modes && term.modes.mouseTrackingMode && term.modes.mouseTrackingMode !== 'none') {
      return true;
    }
    if (Object.prototype.hasOwnProperty.call(altMouseCapableByPid, pid)) {
      return !!altMouseCapableByPid[pid];
    }
    const s = sessions.find(x => String(x.pid) === pid);
    if (s && typeof s.alt_mouse_capable === 'boolean') {
      return s.alt_mouse_capable;
    }
    // Pre-handshake fallback only: match foreground executable basename (never arbitrary path/title text).
    const fg = s ? String(s.foreground || '').trim() : '';
    const base = fg.replace(/^.*[/\\]/, '');
    return mouseTuiImageRe.test(base);
  };

  const sendAltScrollTicks = (dir, count, clientX, clientY) => {
    if (count <= 0 || readOnly) return;
    const ticks = Math.min(6, count);
    let seq = '';
    if (shouldUseSgrWheelForPane()) {
      const { col, row } = clientPointToCell(clientX, clientY);
      const btn = dir < 0 ? 64 : 65;
      const one = '\x1b[<' + btn + ';' + col + ';' + row + 'M';
      for (let i = 0; i < ticks; i++) seq += one;
    } else {
      const appCursor = !!(term.modes && term.modes.applicationCursorKeysMode);
      const one = '\x1b' + (appCursor ? 'O' : '[') + (dir < 0 ? 'A' : 'B');
      for (let i = 0; i < ticks; i++) seq += one;
    }
    if (seq) {
      sendBytes(enc.encode(seq), pane);
    }
  };

  // Smooth rAF + kinetic momentum single-finger touch scroller supporting both:
  // 1) Normal buffer: direct term.scrollLines + GPU-composited sub-pixel translate3d synchronized
  //    with term.onRender (eliminates 1-frame phase jump, row stepping, and _innerRefresh races).
  // 2) Alternate screen / mouse-tracking TUIs (pi, agy fullscreen, etc.): pixel-accurate SGR 1006
  //    mouse wheel (or cursor-key fallback) emission with kinetic momentum.
  const touchState = {
    active: false,
    mode: '', // '' | 'normal' | 'alt' | 'pan-x' | 'pan-y'
    dragging: false,
    brakedMomentum: false,
    scrollbarDragging: false,
    lastUserScrollAt: 0,
    startX: 0,
    startY: 0,
    lastX: 0,
    lastY: 0,
    lastTime: 0,
    velocity: 0,
    pendingDelta: 0,
    virtualScrollTop: 0,
    subRowPx: 0,
    pendingSubRowPx: null,
    pendingRemoveScrollClass: false,
    lastAppliedLine: -1,
    altPendingPx: 0,
    dragRaf: null,
    momentumRaf: null
  };

  const applySubRowTransformNow = px => {
    const clean = (px && px > 0.05) ? px : 0;
    touchState.subRowPx = clean;
    if (screenEl) {
      const nextT = clean > 0 ? ('translate3d(0,' + (-clean).toFixed(2) + 'px,0)') : '';
      if (screenEl.style.transform !== nextT) {
        screenEl.style.transform = nextT;
      }
    }
  };

  const getLogicalSubRowPx = () =>
    touchState.pendingSubRowPx !== null ? touchState.pendingSubRowPx : touchState.subRowPx;

  // Apply deferred sub-pixel offset in the exact same compositor frame right after xterm finishes
  // painting the scrolled rows, preventing a 1-frame reverse jump on row boundaries.
  term.onRender(() => {
    if (touchState.pendingSubRowPx !== null) {
      const target = touchState.pendingSubRowPx;
      touchState.pendingSubRowPx = null;
      applySubRowTransformNow(target);
    }
    if (touchState.pendingRemoveScrollClass && !touchState.dragging && touchState.momentumRaf === null) {
      touchState.pendingRemoveScrollClass = false;
      el.classList.remove('touch-scrolling');
    }
  });

  const clearSubRowOffset = (snapNearest = false) => {
    const prevSub = getLogicalSubRowPx();
    if (snapNearest && prevSub > 0.05) {
      const buf = term.buffer && term.buffer.active;
      const { rowH } = getCellMetrics();
      if (buf && buf.type !== 'alternate' && prevSub >= rowH * 0.5 && buf.viewportY < buf.baseY) {
        term.scrollLines(1);
        touchState.lastAppliedLine = -1;
        touchState.pendingSubRowPx = 0;
        touchState.pendingRemoveScrollClass = true;
        return;
      }
    }
    touchState.pendingSubRowPx = null;
    touchState.pendingRemoveScrollClass = false;
    touchState.lastAppliedLine = -1;
    applySubRowTransformNow(0);
    el.classList.remove('touch-scrolling');
  };

  const stopTouchMomentum = (keepSubOffset = false) => {
    if (touchState.dragRaf) { cancelAnimationFrame(touchState.dragRaf); touchState.dragRaf = null; }
    if (touchState.momentumRaf) { cancelAnimationFrame(touchState.momentumRaf); touchState.momentumRaf = null; }
    touchState.pendingDelta = 0;
    touchState.velocity = 0;
    touchState.altPendingPx = 0;
    if (!keepSubOffset) {
      clearSubRowOffset(false);
    }
  };
  pane.stopTouchMomentum = stopTouchMomentum;
  pane.isTouchDragging = () => touchState.dragging;

  const applyNormalPixelDelta = deltaPx => {
    const buf = term.buffer && term.buffer.active;
    if (!buf || buf.type === 'alternate' || buf.baseY <= 0 || !deltaPx) return true;
    const { rowH } = getCellMetrics();
    const baseY = buf.baseY;
    const maxScroll = baseY * rowH;
    if (maxScroll <= 0) return true;
    if (touchState.lastAppliedLine !== buf.viewportY) {
      touchState.virtualScrollTop = Math.max(0, Math.min(maxScroll, buf.viewportY * rowH + getLogicalSubRowPx()));
    }
    const next = Math.max(0, Math.min(maxScroll, touchState.virtualScrollTop + deltaPx));
    touchState.virtualScrollTop = next;
    const targetLine = Math.min(baseY, Math.max(0, Math.floor(next / rowH)));
    const nextSub = (targetLine >= baseY) ? 0 : (next - targetLine * rowH);
    const lineDiff = targetLine - buf.viewportY;
    touchState.pendingRemoveScrollClass = false;
    if (lineDiff !== 0) {
      term.scrollLines(lineDiff);
      touchState.lastAppliedLine = buf.viewportY;
      // Defer transform reset until term.onRender paints the newly scrolled rows in the same frame.
      touchState.pendingSubRowPx = buf.viewportY >= buf.baseY ? 0 : nextSub;
    } else {
      touchState.lastAppliedLine = buf.viewportY;
      if (touchState.pendingSubRowPx !== null) {
        touchState.pendingSubRowPx = buf.viewportY >= buf.baseY ? 0 : nextSub;
      } else {
        applySubRowTransformNow(buf.viewportY >= buf.baseY ? 0 : nextSub);
      }
    }
    return (deltaPx < 0 && next <= 0.5) || (deltaPx > 0 && next >= maxScroll - 0.5);
  };

  const applyAltPixelDelta = deltaPx => {
    if (!deltaPx) return false;
    const { rowH } = getCellMetrics();
    const stepPx = Math.max(12, rowH);
    touchState.altPendingPx += deltaPx;
    const ticks = Math.trunc(touchState.altPendingPx / stepPx);
    if (ticks !== 0) {
      touchState.altPendingPx -= ticks * stepPx;
      sendAltScrollTicks(ticks < 0 ? -1 : 1, Math.abs(ticks), touchState.lastX, touchState.lastY);
    }
    return false;
  };

  const applyPanXDelta = deltaPx => {
    if (!deltaPx) return true;
    const maxX = Math.max(0, el.scrollWidth - el.clientWidth);
    if (maxX <= 1) return true;
    const next = Math.max(0, Math.min(maxX, el.scrollLeft + deltaPx));
    el.scrollLeft = next;
    return (deltaPx < 0 && next <= 0.5) || (deltaPx > 0 && next >= maxX - 0.5);
  };

  const applyPanStageYDelta = deltaPx => {
    if (!deltaPx) return true;
    const maxY = Math.max(0, el.scrollHeight - el.clientHeight);
    if (maxY <= 1) return true;
    const next = Math.max(0, Math.min(maxY, el.scrollTop + deltaPx));
    el.scrollTop = next;
    return (deltaPx < 0 && next <= 0.5) || (deltaPx > 0 && next >= maxY - 0.5);
  };

  const applyTouchPixelDelta = deltaPx => {
    if (touchState.mode === 'pan-x') {
      return applyPanXDelta(deltaPx);
    }
    if (touchState.mode === 'pan-y') {
      return applyPanStageYDelta(deltaPx);
    }
    if (touchState.mode === 'alt') {
      // When host-locked canvas overflows vertically (e.g. IME open or zoomed font), let stage
      // scroll pan to the obscured top/bottom (such as the input bar) before forwarding SGR wheel.
      const maxStageY = el.classList.contains('host-locked') ? Math.max(0, el.scrollHeight - el.clientHeight) : 0;
      if (maxStageY > 1) {
        if (deltaPx < 0 && el.scrollTop > 0.5) {
          const used = Math.min(el.scrollTop, -deltaPx);
          el.scrollTop = Math.max(0, el.scrollTop - used);
          const rem = deltaPx + used;
          return rem < -0.1 ? applyAltPixelDelta(rem) : false;
        }
        if (deltaPx > 0 && el.scrollTop < maxStageY - 0.5) {
          const used = Math.min(maxStageY - el.scrollTop, deltaPx);
          el.scrollTop = Math.min(maxStageY, el.scrollTop + used);
          const rem = deltaPx - used;
          return rem > 0.1 ? applyAltPixelDelta(rem) : false;
        }
      }
      return applyAltPixelDelta(deltaPx);
    }
    if (touchState.mode === 'normal') {
      // When host-locked canvas is taller than the visible pane (e.g. IME open), let stage scroll absorb edges cleanly.
      const maxStageY = el.classList.contains('host-locked') ? Math.max(0, el.scrollHeight - el.clientHeight) : 0;
      if (maxStageY > 1) {
        if (deltaPx < 0 && el.scrollTop > 0.5) {
          const used = Math.min(el.scrollTop, -deltaPx);
          el.scrollTop = Math.max(0, el.scrollTop - used);
          const rem = deltaPx + used;
          return rem < -0.1 ? applyNormalPixelDelta(rem) : false;
        }
        const buf = term.buffer && term.buffer.active;
        if (deltaPx > 0 && buf && buf.type !== 'alternate' && el.scrollTop < maxStageY - 0.5) {
          if (buf.viewportY >= buf.baseY) {
            return applyPanStageYDelta(deltaPx);
          }
          const { rowH } = getCellMetrics();
          const maxScroll = buf.baseY * rowH;
          const prevTop = (touchState.lastAppliedLine === buf.viewportY)
            ? touchState.virtualScrollTop
            : Math.max(0, Math.min(maxScroll, buf.viewportY * rowH + getLogicalSubRowPx()));
          const availInner = Math.max(0, maxScroll - prevTop);
          const hitInner = applyNormalPixelDelta(deltaPx);
          if (hitInner) {
            const rem = deltaPx - availInner;
            return rem > 0.1 ? applyPanStageYDelta(rem) : false;
          }
          return false;
        }
      }
      return applyNormalPixelDelta(deltaPx);
    }
    return true;
  };

  const scrollPaneToBottom = () => {
    if (tabPanes.get(pid) !== pane) return;
    stopTouchMomentum();
    pane.isAutoScrolling = true;
    try {
      term.scrollToBottom();
      const buf = term.buffer && term.buffer.active;
      if (vpEl) {
        const maxScroll = Math.max(0, vpEl.scrollHeight - vpEl.clientHeight);
        if (buf && buf.viewportY >= buf.baseY && maxScroll - vpEl.scrollTop > 2) {
          vpEl.scrollTop = maxScroll;
        }
        touchState.virtualScrollTop = Math.max(vpEl.scrollTop, maxScroll);
      }
      const maxStageY = el.classList.contains('host-locked') ? Math.max(0, el.scrollHeight - el.clientHeight) : 0;
      if (el.scrollTop !== maxStageY) el.scrollTop = maxStageY;
      if (document.documentElement.scrollTop !== 0) document.documentElement.scrollTop = 0;
      if (document.body.scrollTop !== 0) document.body.scrollTop = 0;
    } finally {
      if (pane.autoScrollUnlockRaf) cancelAnimationFrame(pane.autoScrollUnlockRaf);
      pane.autoScrollUnlockRaf = requestAnimationFrame(() => {
        pane.autoScrollUnlockRaf = null;
        try {
          if (tabPanes.get(pid) !== pane) return;
          if (pane.followBottom || Date.now() < pane.stickBottomUntil) {
            const buf = term.buffer && term.buffer.active;
            if (buf && buf.baseY > buf.viewportY) {
              term.scrollToBottom();
            }
            if (vpEl) {
              const maxScroll = Math.max(0, vpEl.scrollHeight - vpEl.clientHeight);
              if (maxScroll - vpEl.scrollTop > 2) {
                vpEl.scrollTop = maxScroll;
              }
              touchState.virtualScrollTop = vpEl.scrollTop;
            }
            const maxStageY2 = el.classList.contains('host-locked') ? Math.max(0, el.scrollHeight - el.clientHeight) : 0;
            if (el.scrollTop !== maxStageY2) el.scrollTop = maxStageY2;
            if (document.documentElement.scrollTop !== 0) document.documentElement.scrollTop = 0;
            if (document.body.scrollTop !== 0) document.body.scrollTop = 0;
          }
        } finally {
          pane.isAutoScrolling = false;
        }
      });
    }
  };
  pane.scrollToBottom = scrollPaneToBottom;

  const isNearBottom = () => {
    const buf = term.buffer && term.buffer.active;
    const xtermAtBottom = !buf || buf.baseY <= 0 || (buf.baseY - buf.viewportY) <= 1;
    if (!xtermAtBottom) return false;
    if (el.classList.contains('host-locked')) {
      const maxStageY = Math.max(0, el.scrollHeight - el.clientHeight);
      if (maxStageY > 2 && (maxStageY - el.scrollTop) > 4) {
        return false;
      }
    }
    return true;
  };

  const updateFollow = (wakeFab = true) => {
    if (pane.isResizing || pane.isAutoScrolling || touchState.dragging || tabPanes.get(pid) !== pane) return;
    if (Date.now() < pane.stickBottomUntil) {
      pane.followBottom = true;
      if (!isNearBottom()) {
        scrollPaneToBottom();
      }
      if (String(currentPid) === pid) {
        setBottomFabVisible(false);
      }
      return;
    }
    const scrollingUpMomentum = touchState.momentumRaf !== null && touchState.velocity < 0;
    pane.followBottom = scrollingUpMomentum ? false : isNearBottom();
    if (String(currentPid) === pid) {
      setBottomFabVisible(!pane.followBottom, touchState.momentumRaf === null, wakeFab);
    }
  };
  pane.updateFollow = updateFollow;

  const cancelStickyBottomForUserScroll = () => {
    pane.stickBottomUntil = 0;
    pane.isResizing = false;
    pane.isAutoScrolling = false;
    pane.followBottom = false;
    if (pane.autoScrollUnlockRaf) { cancelAnimationFrame(pane.autoScrollUnlockRaf); pane.autoScrollUnlockRaf = null; }
    if (pane.stickScrollTimer) { clearTimeout(pane.stickScrollTimer); pane.stickScrollTimer = null; }
    if (pane.stickScrollTimer2) { clearTimeout(pane.stickScrollTimer2); pane.stickScrollTimer2 = null; }
    if (pane.stickScrollRaf) { cancelAnimationFrame(pane.stickScrollRaf); pane.stickScrollRaf = null; }
    if (pane.resizeGuardTimer) { clearTimeout(pane.resizeGuardTimer); pane.resizeGuardTimer = null; }
    if (pane.resizeUnlockRaf) { cancelAnimationFrame(pane.resizeUnlockRaf); pane.resizeUnlockRaf = null; }
    if (String(currentPid) === pid) {
      setBottomFabVisible(true, !touchState.dragging);
    }
  };

  const canPanX = () =>
    el.classList.contains('host-locked') && (el.scrollWidth > el.clientWidth + 2);
  const canPanStageY = () =>
    el.classList.contains('host-locked') && (el.scrollHeight > el.clientHeight + 2);

  const getCustomTouchMode = () => {
    if (!vpEl) return '';
    if (term.hasSelection && term.hasSelection()) return '';
    const buf = term.buffer && term.buffer.active;
    if (!buf) return '';
    const mouseActive = !!(term.modes && term.modes.mouseTrackingMode && term.modes.mouseTrackingMode !== 'none');
    if (mouseActive || buf.type === 'alternate') {
      return 'alt';
    }
    if (buf.baseY > 0) {
      return 'normal';
    }
    if (canPanStageY()) {
      return 'pan-y';
    }
    return '';
  };

  const abortTouchDrag = (snapNearest = true, hadMomentum = false) => {
    const needFollow = touchState.dragging || touchState.brakedMomentum || hadMomentum;
    if (touchState.dragRaf) { cancelAnimationFrame(touchState.dragRaf); touchState.dragRaf = null; }
    touchState.active = false;
    touchState.mode = '';
    touchState.dragging = false;
    touchState.brakedMomentum = false;
    touchState.pendingDelta = 0;
    touchState.velocity = 0;
    touchState.altPendingPx = 0;
    clearSubRowOffset(snapNearest);
    if (needFollow) {
      updateFollow(false);
    }
  };

  el.addEventListener('touchstart', e => {
    const hadMomentum = touchState.momentumRaf !== null;
    if (hadMomentum) {
      // Tapping to brake kinetic momentum must not immediately pop up the soft keyboard.
      pane.lastTouchDragEndAt = performance.now();
    }
    stopTouchMomentum(hadMomentum);
    const singleTouch = e.touches && e.touches.length === 1;
    const mode = singleTouch ? getCustomTouchMode() : '';
    const panXAvail = singleTouch && canPanX();
    if (!mode && !panXAvail) {
      abortTouchDrag(true, hadMomentum);
      return;
    }
    const t = e.touches[0];
    touchState.active = true;
    touchState.mode = mode;
    touchState.dragging = false;
    touchState.brakedMomentum = hadMomentum;
    touchState.startX = t.clientX;
    touchState.startY = t.clientY;
    touchState.lastX = t.clientX;
    touchState.lastY = t.clientY;
    touchState.lastTime = performance.now();
    touchState.velocity = 0;
    touchState.pendingDelta = 0;
    touchState.altPendingPx = 0;
    touchState.lastAppliedLine = -1;
    if (mode === 'normal') {
      const buf = term.buffer && term.buffer.active;
      const { rowH } = getCellMetrics();
      touchState.virtualScrollTop = buf ? (buf.viewportY * rowH + getLogicalSubRowPx()) : 0;
      touchState.lastAppliedLine = buf ? buf.viewportY : -1;
    } else {
      clearSubRowOffset(false);
    }
  }, { capture: true, passive: true });

  el.addEventListener('touchmove', e => {
    if (!touchState.active || !e.touches || e.touches.length !== 1) return;
    const verticalMode = getCustomTouchMode();
    const panXAvail = canPanX();
    if (!touchState.dragging && !verticalMode && !panXAvail) {
      abortTouchDrag(true, false);
      return;
    }
    if (touchState.dragging && touchState.mode !== 'pan-x') {
      if (!verticalMode) {
        abortTouchDrag(true, false);
        return;
      }
      if (verticalMode !== touchState.mode) {
        touchState.mode = verticalMode;
        touchState.pendingDelta = 0;
        touchState.altPendingPx = 0;
        clearSubRowOffset(false);
      }
    }
    const t = e.touches[0];
    let justStartedDrag = false;
    if (!touchState.dragging) {
      const dx = Math.abs(t.clientX - touchState.startX);
      const dy = Math.abs(t.clientY - touchState.startY);
      if (dy < 5 && dx < 5) {
        // Prevent xterm.js built-in handleTouchMove from sneaking in during the 5px touch-slop deadzone.
        e.stopImmediatePropagation();
        return;
      }
      if (dx > dy * 1.25) {
        if (panXAvail) {
          justStartedDrag = true;
          touchState.mode = 'pan-x';
          touchState.dragging = true;
          touchState.brakedMomentum = false;
          touchState.lastUserScrollAt = performance.now();
          pane.lastTouchDragEndAt = touchState.lastUserScrollAt;
          const signX = t.clientX >= touchState.startX ? 1 : -1;
          touchState.lastX = touchState.startX + signX * 4;
          touchState.lastY = t.clientY;
        } else {
          abortTouchDrag(true, false);
          e.stopImmediatePropagation();
          return;
        }
      } else {
        if (!verticalMode) {
          abortTouchDrag(true, false);
          e.stopImmediatePropagation();
          return;
        }
        justStartedDrag = true;
        touchState.mode = verticalMode;
        touchState.dragging = true;
        touchState.brakedMomentum = false;
        touchState.lastUserScrollAt = performance.now();
        pane.lastTouchDragEndAt = touchState.lastUserScrollAt;
        if (verticalMode === 'normal') {
          el.classList.add('touch-scrolling');
          const buf = term.buffer && term.buffer.active;
          const { rowH } = getCellMetrics();
          touchState.virtualScrollTop = buf ? (buf.viewportY * rowH + getLogicalSubRowPx()) : 0;
          touchState.lastAppliedLine = buf ? buf.viewportY : -1;
          if (t.clientY - touchState.startY > 0) {
            cancelStickyBottomForUserScroll();
          }
        }
        // Preserve initial drag progress past the 4px deadzone for immediate finger response.
        const signY = t.clientY >= touchState.startY ? 1 : -1;
        touchState.lastY = touchState.startY + signY * 4;
        touchState.lastX = t.clientX;
      }
    }
    e.preventDefault();
    e.stopImmediatePropagation();
    const now = performance.now();
    touchState.lastUserScrollAt = now;
    const mode = touchState.mode;
    const delta = (mode === 'pan-x') ? (touchState.lastX - t.clientX) : (touchState.lastY - t.clientY);
    if (mode === 'normal' || mode === 'pan-y' || (mode === 'alt' && canPanStageY())) {
      if (delta < 0) {
        if (pane.followBottom || pane.stickBottomUntil > 0 || pane.isAutoScrolling || pane.isResizing) {
          cancelStickyBottomForUserScroll();
        } else if (String(currentPid) === pid) {
          keepBottomFabAwake(false);
        }
      } else if (String(currentPid) === pid) {
        keepBottomFabAwake(false);
      }
    }
    pane.lastTouchDragEndAt = now;
    if (justStartedDrag) {
      const dt0 = Math.max(12, now - touchState.lastTime);
      touchState.velocity = Math.max(-6, Math.min(6, delta / dt0));
    } else {
      const dt = Math.max(1, now - touchState.lastTime);
      const instV = delta / dt;
      touchState.velocity = Math.max(-6, Math.min(6, touchState.velocity * 0.35 + instV * 0.65));
    }
    touchState.lastX = t.clientX;
    touchState.lastY = t.clientY;
    touchState.lastTime = now;
    touchState.pendingDelta += delta;
    if (!touchState.dragRaf) {
      touchState.dragRaf = requestAnimationFrame(() => {
        touchState.dragRaf = null;
        if (tabPanes.get(pid) !== pane) return;
        const d = touchState.pendingDelta;
        touchState.pendingDelta = 0;
        if (d !== 0) {
          applyTouchPixelDelta(d);
        }
      });
    }
  }, { capture: true, passive: false });

  const finishTouchScroll = (cancelled = false) => {
    if (!touchState.active && !touchState.dragging) return;
    const wasDragging = touchState.dragging;
    const hadBraked = touchState.brakedMomentum;
    const mode = touchState.mode;
    touchState.active = false;
    touchState.dragging = false;
    touchState.brakedMomentum = false;
    if (touchState.dragRaf) {
      cancelAnimationFrame(touchState.dragRaf);
      touchState.dragRaf = null;
    }
    if (!cancelled && touchState.pendingDelta !== 0) {
      applyTouchPixelDelta(touchState.pendingDelta);
    }
    touchState.pendingDelta = 0;
    if (!wasDragging) {
      clearSubRowOffset(true);
      if (hadBraked) updateFollow(false);
      return;
    }
    pane.lastTouchDragEndAt = performance.now();
    touchState.lastUserScrollAt = pane.lastTouchDragEndAt;
    const syncFollow = mode === 'normal' || mode === 'pan-y' || (mode === 'alt' && canPanStageY());
    const minVel = mode === 'alt' ? 0.16 : 0.12;
    // Never launch kinetic momentum if interrupted by touchcancel or if finger paused before lifting.
    if (cancelled || performance.now() - touchState.lastTime > 80 || Math.abs(touchState.velocity) < minVel) {
      touchState.velocity = 0;
      touchState.altPendingPx = 0;
      clearSubRowOffset(true);
      if (syncFollow) updateFollow(true);
      return;
    }
    const decayBase = mode === 'alt' ? 0.915 : 0.945;
    const stopVel = mode === 'alt' ? 0.08 : 0.04;
    let prevTs = performance.now();
    const stepMomentum = ts => {
      const modeStillValid = mode === 'pan-x' ? canPanX() : (getCustomTouchMode() === mode);
      if (tabPanes.get(pid) !== pane || !modeStillValid) {
        touchState.momentumRaf = null;
        touchState.velocity = 0;
        clearSubRowOffset(true);
        if (syncFollow) updateFollow(true);
        return;
      }
      touchState.lastUserScrollAt = performance.now();
      const dt = Math.min(48, Math.max(1, ts - prevTs));
      prevTs = ts;
      const hitEdge = applyTouchPixelDelta(touchState.velocity * dt);
      touchState.velocity *= Math.pow(decayBase, dt / 16.67);
      if (hitEdge || Math.abs(touchState.velocity) < stopVel) {
        touchState.momentumRaf = null;
        touchState.velocity = 0;
        touchState.altPendingPx = 0;
        clearSubRowOffset(true);
        if (syncFollow) updateFollow(true);
        return;
      }
      touchState.momentumRaf = requestAnimationFrame(stepMomentum);
    };
    touchState.momentumRaf = requestAnimationFrame(stepMomentum);
  };
  el.addEventListener('touchend', () => finishTouchScroll(false), { capture: true, passive: true });
  el.addEventListener('touchcancel', () => finishTouchScroll(true), { capture: true, passive: true });

  // On Windows ConPTY, mouse-enable DECSET (?1000/?1006) is consumed by conhost, so xterm.js
  // sees mouseTrackingMode==='none' in alt-screen and falls back to Up/Down arrows on wheel.
  // Intercept wheel for mouse-capable alt-screen TUIs (e.g. pi) and emit SGR 1006 wheel events.
  if (typeof term.attachCustomWheelEventHandler === 'function') {
    let altWheelRemainder = 0;
    term.attachCustomWheelEventHandler(e => {
      const buf = term.buffer && term.buffer.active;
      const mouseActive = !!(term.modes && term.modes.mouseTrackingMode && term.modes.mouseTrackingMode !== 'none');
      const isAltOrMouse = !!(buf && buf.type === 'alternate') || mouseActive;
      if (isAltOrMouse && e.deltaY !== 0 && !e.shiftKey && el.classList.contains('host-locked')) {
        const maxStageY = Math.max(0, el.scrollHeight - el.clientHeight);
        if (maxStageY > 2) {
          const { rowH } = getCellMetrics();
          const deltaPx = e.deltaMode === WheelEvent.DOM_DELTA_LINE
            ? e.deltaY * Math.max(12, rowH * 3)
            : (e.deltaMode === WheelEvent.DOM_DELTA_PAGE ? e.deltaY * Math.max(80, el.clientHeight) : e.deltaY);
          if ((deltaPx > 0 && el.scrollTop < maxStageY - 1) || (deltaPx < 0 && el.scrollTop > 1)) {
            stopTouchMomentum(false);
            touchState.lastUserScrollAt = performance.now();
            if (deltaPx < 0) {
              cancelStickyBottomForUserScroll();
            } else if (String(currentPid) === pid) {
              keepBottomFabAwake(true);
            }
            el.scrollTop = Math.max(0, Math.min(maxStageY, el.scrollTop + deltaPx));
            altWheelRemainder = 0;
            e.preventDefault();
            e.stopPropagation();
            updateFollow(true);
            return false;
          }
        }
      }
      if (!buf || buf.type !== 'alternate' || mouseActive || !shouldUseSgrWheelForPane()) {
        altWheelRemainder = 0;
        return true;
      }
      if (e.deltaY === 0 || e.shiftKey) return true;
      e.preventDefault();
      e.stopPropagation();
      if (readOnly) return false;
      const { rowH } = getCellMetrics();
      let linesFloat = 0;
      if (e.deltaMode === WheelEvent.DOM_DELTA_LINE) {
        linesFloat = e.deltaY;
      } else if (e.deltaMode === WheelEvent.DOM_DELTA_PAGE) {
        linesFloat = e.deltaY * (term.rows || 24);
      } else {
        linesFloat = e.deltaY / Math.max(12, rowH * 2.5);
      }
      if (altWheelRemainder * linesFloat < 0) {
        altWheelRemainder = 0;
      }
      altWheelRemainder += linesFloat;
      let ticks = Math.trunc(altWheelRemainder);
      if (ticks === 0 && Math.abs(e.deltaY) >= 24) {
        ticks = e.deltaY < 0 ? -1 : 1;
        altWheelRemainder = 0;
      } else {
        altWheelRemainder -= ticks;
      }
      if (ticks !== 0) {
        sendAltScrollTicks(ticks < 0 ? -1 : 1, Math.min(6, Math.abs(ticks)), e.clientX, e.clientY);
      }
      return false;
    });
  }
  el.addEventListener('wheel', e => {
    const buf = term.buffer && term.buffer.active;
    const stageOverflow = el.classList.contains('host-locked') && (el.scrollHeight - el.clientHeight > 2);
    if ((buf && buf.baseY > 0) || stageOverflow) {
      stopTouchMomentum(false);
      touchState.lastUserScrollAt = performance.now();
      if (e.deltaY < 0) {
        cancelStickyBottomForUserScroll();
      } else if (String(currentPid) === pid) {
        keepBottomFabAwake(true);
      }
    }
  }, { passive: true });
  el.addEventListener('scroll', () => updateFollow(isRecentUserScroll()), { passive: true });

  const isRecentUserScroll = () =>
    touchState.dragging ||
    touchState.momentumRaf !== null ||
    touchState.scrollbarDragging ||
    (performance.now() - touchState.lastUserScrollAt < 350);

  // xterm.js fires term.onScroll on every buffer line appended during streaming output even when
  // the user is stationary in scrollback; only wake a faded FAB on real user scroll gestures.
  term.onScroll(() => updateFollow(isRecentUserScroll()));
  if (vpEl) {
    const endScrollbarDrag = () => {
      if (!touchState.scrollbarDragging) return;
      touchState.scrollbarDragging = false;
      touchState.lastUserScrollAt = performance.now();
      updateFollow(true);
    };
    vpEl.addEventListener('pointerdown', e => {
      // Desktop user grabbing the scrollbar track/thumb must immediately release sticky-bottom.
      if (e.offsetX > vpEl.clientWidth) {
        const buf = term.buffer && term.buffer.active;
        if (buf && buf.baseY > 0) {
          stopTouchMomentum(false);
          touchState.scrollbarDragging = true;
          touchState.lastUserScrollAt = performance.now();
          cancelStickyBottomForUserScroll();
          window.addEventListener('pointerup', endScrollbarDrag, { once: true });
          window.addEventListener('pointercancel', endScrollbarDrag, { once: true });
        }
      }
    }, { passive: true });
    vpEl.addEventListener('scroll', () => updateFollow(isRecentUserScroll()), { passive: true });
  }
  term.onWriteParsed(() => {
    if (pane.followBottom || Date.now() < pane.stickBottomUntil) {
      scrollPaneToBottom();
    }
    updateFollow(false);
  });

  // If user manually zoomed font larger than viewport, allow wheel at inner boundary to scroll outer pane too.
  el.addEventListener('wheel', e => {
    const buf = term.buffer && term.buffer.active;
    if (buf && buf.type === 'alternate') return;
    const vp = el.querySelector('.xterm-viewport');
    if (!vp) return;
    const outerOverflow = el.scrollHeight - el.clientHeight;
    if (outerOverflow <= 2) return;
    if (e.deltaY > 0) {
      const innerAtBottom = (vp.scrollHeight - vp.clientHeight - vp.scrollTop) <= 2;
      if (innerAtBottom && el.scrollTop < outerOverflow) {
        touchState.lastUserScrollAt = performance.now();
        el.scrollTop = Math.min(outerOverflow, el.scrollTop + e.deltaY);
        updateFollow(true);
      }
    } else if (e.deltaY < 0) {
      const innerAtTop = vp.scrollTop <= 2;
      if (innerAtTop && el.scrollTop > 0) {
        touchState.lastUserScrollAt = performance.now();
        cancelStickyBottomForUserScroll();
        el.scrollTop = Math.max(0, el.scrollTop + e.deltaY);
        updateFollow(true);
      }
    }
  }, { passive: true });

  // Drop auto-generated terminal query responses (DECRPM like ESC[?2026;0$y, DA1/2/3,
  // CPR, Kitty keyboard report, XTVERSION/DCS, OSC rgb color reports) so xterm.js never
  // injects duplicate replies into the local PTY stdin alongside the host terminal.
  const termAutoReplyRe = /\x1b\[\??[0-9;]*\$y|\x1b\[[?>=][0-9;]*c|\x1b\[\??[0-9]+;[0-9]+R|\x1b\[\?[0-9]+u|\x1bP[^\x1b]*\x1b\\|\x1b\](?:4;\d+|1[0-9]);rgb:[^\x07\x1b]*(?:\x07|\x1b\\)/g;
  term.onData(data => {
    let cleaned = data.indexOf('\x1b') >= 0 ? data.replace(termAutoReplyRe, '') : data;
    if (!cleaned) return;
    if (stickyMods.ctrl > 0 || stickyMods.alt > 0) {
      cleaned = applyStickyModifiers(cleaned);
    }
    pane.followBottom = true;
    scrollPaneToBottom();
    if (String(currentPid) === pid) {
      setBottomFabVisible(false);
    }
    sendBytes(enc.encode(cleaned), pane);
  });
  term.onTitleChange(title => {
    if (title && title.trim()) {
      liveTitles[pid] = title.trim();
      if (String(currentPid) === pid) {
        document.title = title.trim() + ' - iFlyTerm';
      }
      renderTabs();
    }
  });

  tabPanes.set(pid, pane);
  return pane;
}

function disposePane(pid) {
  pid = String(pid);
  const p = tabPanes.get(pid);
  if (!p) return;
  if (p.stopTouchMomentum) p.stopTouchMomentum();
  if (p.reconnectTimer) { clearTimeout(p.reconnectTimer); p.reconnectTimer = null; }
  if (p.resizeGuardTimer) { clearTimeout(p.resizeGuardTimer); p.resizeGuardTimer = null; }
  if (p.resizeUnlockRaf) { cancelAnimationFrame(p.resizeUnlockRaf); p.resizeUnlockRaf = null; }
  if (p.autoScrollUnlockRaf) { cancelAnimationFrame(p.autoScrollUnlockRaf); p.autoScrollUnlockRaf = null; }
  if (p.stickScrollTimer) { clearTimeout(p.stickScrollTimer); p.stickScrollTimer = null; }
  if (p.stickScrollTimer2) { clearTimeout(p.stickScrollTimer2); p.stickScrollTimer2 = null; }
  if (p.stickScrollRaf) { cancelAnimationFrame(p.stickScrollRaf); p.stickScrollRaf = null; }
  if (p.ptyResizeTimer) { clearTimeout(p.ptyResizeTimer); p.ptyResizeTimer = null; }
  if (p.ws) { try { p.ws.onclose = null; p.ws.close(); } catch {} p.ws = null; }
  detachPaneWebgl(p);
  tabPanes.delete(pid);
  try { p.term.dispose(); } catch {}
  p.el.remove();
}

// Two-finger pinch-to-zoom font size on terminal stage (debounced fit)
let pinchState = null;
function touchPairDist(t1, t2) {
  const dx = t1.clientX - t2.clientX;
  const dy = t1.clientY - t2.clientY;
  return Math.hypot(dx, dy);
}
termWrap.addEventListener('touchstart', e => {
  if (e.touches && e.touches.length === 2) {
    const d = touchPairDist(e.touches[0], e.touches[1]);
    if (d > 12) {
      pinchState = { startDist: d, startFontSize: fontSize, moved: false };
    }
  } else {
    pinchState = null;
  }
}, { capture: true, passive: true });
termWrap.addEventListener('touchmove', e => {
  if (!pinchState || !e.touches || e.touches.length !== 2) return;
  const d = touchPairDist(e.touches[0], e.touches[1]);
  if (d <= 0) return;
  const ratio = d / pinchState.startDist;
  const nextPx = Math.max(7, Math.min(24, Math.round(pinchState.startFontSize * ratio)));
  pinchState.moved = true;
  e.preventDefault();
  if (nextPx !== fontSize) {
    setTermFontSize(nextPx, { persist: false, debounceMs: 120 });
  }
}, { capture: true, passive: false });
function finishPinchZoom() {
  if (!pinchState) return;
  const wasMoved = pinchState.moved;
  pinchState = null;
  if (wasMoved) {
    try { localStorage.setItem(LS_TERM_FONT_SIZE, String(fontSize)); } catch {}
    applyResize(true, 1500, 0);
  }
}
termWrap.addEventListener('touchend', e => {
  if (!e.touches || e.touches.length < 2) finishPinchZoom();
}, { capture: true, passive: true });
termWrap.addEventListener('touchcancel', finishPinchZoom, { capture: true, passive: true });

// Click/tap anywhere in terminal container restores focus unless user selected text or dragged to scroll.
let termPointerDownPos = null;
termWrap.addEventListener('pointerdown', e => {
  termPointerDownPos = { x: e.clientX, y: e.clientY };
}, { passive: true });
termWrap.addEventListener('pointercancel', () => { termPointerDownPos = null; }, { passive: true });
termWrap.addEventListener('pointerup', e => {
  const down = termPointerDownPos;
  termPointerDownPos = null;
  if (down && (Math.abs(e.clientX - down.x) > 8 || Math.abs(e.clientY - down.y) > 8)) {
    return;
  }
  const p = activePane();
  if (!p) return;
  if ((p.isTouchDragging && p.isTouchDragging()) || performance.now() - (p.lastTouchDragEndAt || 0) < 350) {
    return;
  }
  const sel = window.getSelection ? window.getSelection().toString() : '';
  if (!sel && !p.term.hasSelection()) {
    p.term.focus();
  }
});
window.addEventListener('focus', () => {
  if (remoteExpired) return;
  if (document.activeElement !== imeInput) {
    focusActiveTerm();
  }
  const p = activePane();
  if (p && (!p.ws || p.ws.readyState === WebSocket.CLOSED)) {
    connectPane(p, p.hasLoaded);
  }
});
document.addEventListener('visibilitychange', () => {
  if (remoteExpired) return;
  if (!document.hidden) {
    const p = activePane();
    if (p) {
      ensurePaneWebgl(p);
      if (!p.ws || p.ws.readyState === WebSocket.CLOSED) {
        connectPane(p, p.hasLoaded);
      }
    }
  }
});
window.addEventListener('online', () => {
  if (remoteExpired) return;
  const p = activePane();
  if (p && (!p.ws || p.ws.readyState === WebSocket.CLOSED)) {
    connectPane(p, p.hasLoaded);
  }
});
statusEl.onclick = () => {
  if (remoteExpired) return;
  const p = activePane();
  if (p) connectPane(p, false);
};

// Client-side WebSocket heartbeat check every 25s (catches half-open mobile links).
wsHeartbeatTimer = setInterval(() => {
  if (remoteExpired) return;
  if (!document.hidden) {
    const p = activePane();
    if (p && (!p.ws || p.ws.readyState === WebSocket.CLOSED)) {
      connectPane(p, p.hasLoaded);
    }
  }
}, 25000);

function displayTitle(s) {
  if (liveTitles[s.pid]) return liveTitles[s.pid];
  if (s.title && s.title.toLowerCase() !== (s.shell || '').toLowerCase()) return s.title;
  return s.foreground || s.shell || ('PID ' + s.pid);
}

function updateMetaBar() {
  const s = sessions.find(x => String(x.pid) === String(currentPid));
  if (!s) {
    metaInfo.textContent = sessions.length ? '请选择上方标签页' : '暂无活跃终端标签页（可点 + 新建）';
    return;
  }
  metaInfo.textContent = '#' + s.pid + ' · ' + s.cwd + ' · ' + s.cols + '×' + s.rows;
}

function renderTabs() {
  tabbar.querySelectorAll('.tab').forEach(el => el.remove());
  for (const s of sessions) {
    const btn = document.createElement('div');
    const rst = retryStates[String(s.pid)];
    let extraCls = '';
    if (rst && rst.status === 'counting') extraCls = ' retry-counting';
    else if (rst && rst.status === 'exhausted') extraCls = ' retry-exhausted';
    btn.className = 'tab' + (String(s.pid) === String(currentPid) ? ' active' : '') + extraCls;
    btn.title = displayTitle(s) + '\nPID: ' + s.pid + '\n目录: ' + s.cwd + '\n尺寸: ' + s.cols + 'x' + s.rows;

    const dot = document.createElement('span');
    dot.className = 'dot';
    const titleSpan = document.createElement('span');
    titleSpan.className = 'title';
    titleSpan.textContent = displayTitle(s);
    const closeBtn = document.createElement('span');
    closeBtn.className = 'close';
    closeBtn.textContent = '×';
    closeBtn.title = '关闭此标签页';
    closeBtn.onclick = e => {
      e.stopPropagation();
      closeTabWithConfirm(s);
    };

    btn.appendChild(dot);
    btn.appendChild(titleSpan);
    btn.appendChild(closeBtn);
    btn.onclick = () => switchTab(String(s.pid));
    tabbar.insertBefore(btn, btnNewTab);
  }
  // Sync mobile dropdown tab switcher
  if (mobileTabSelect) {
    mobileTabSelect.innerHTML = '';
    if (sessions.length === 0) {
      const opt = document.createElement('option');
      opt.value = '';
      opt.textContent = '暂无活跃终端（点 + 新建）';
      mobileTabSelect.appendChild(opt);
    } else {
      for (const s of sessions) {
        const opt = document.createElement('option');
        opt.value = String(s.pid);
        const rst = retryStates[String(s.pid)];
        const prefix = (rst && rst.status === 'counting') ? '[等待] ' : (rst && rst.status === 'exhausted') ? '[!] ' : '● ';
        opt.textContent = prefix + displayTitle(s) + ' (#' + s.pid + ')';
        if (String(s.pid) === String(currentPid)) opt.selected = true;
        mobileTabSelect.appendChild(opt);
      }
    }
    btnMobileCloseTab.disabled = !currentPid;
  }
  updateMetaBar();
}

function markResizeStart(stickyMs = 1500) {
  const p = activePane();
  if (!p) return;
  if (p.stopTouchMomentum) p.stopTouchMomentum();
  // Cancel any pending unlock rAF from an earlier resize so it cannot unlock this new cycle early.
  if (p.resizeUnlockRaf) { cancelAnimationFrame(p.resizeUnlockRaf); p.resizeUnlockRaf = null; }
  // Lock followBottom BEFORE container shrink fires DOM scroll events that would falsely clear it.
  p.isResizing = true;
  if (p.followBottom || Date.now() < p.stickBottomUntil) {
    p.followBottom = true;
    p.stickBottomUntil = Math.max(p.stickBottomUntil, Date.now() + stickyMs);
    p.scrollToBottom();
  }
  if (p.resizeGuardTimer) clearTimeout(p.resizeGuardTimer);
  p.resizeGuardTimer = setTimeout(() => {
    p.resizeGuardTimer = null;
    if (tabPanes.get(p.pid) !== p) return;
    p.isResizing = false;
    if (p.followBottom || Date.now() < p.stickBottomUntil) {
      p.scrollToBottom();
    }
    p.updateFollow(false);
  }, 600);
}
function isHostWidthLocked(p) {
  if (!p) return true;
  if (p.hostHeadless) return false;
  return !p.fitLocalWidth;
}

function updateFitModeButton() {
  const p = activePane();
  if (btnOpenDesktop) {
    const showDesktopBtn = !!(desktopTerminalSupported && !remoteWebSession && p && p.infoReceived && p.hostHeadless);
    btnOpenDesktop.classList.toggle('hidden', !showDesktopBtn);
  }
  if (!btnFitMode) return;
  if (!p || !p.infoReceived) {
    btnFitMode.textContent = '电脑宽';
    btnFitMode.disabled = true;
    btnFitMode.classList.remove('active');
    return;
  }
  if (p.hostHeadless) {
    btnFitMode.textContent = '自适应';
    btnFitMode.disabled = true;
    btnFitMode.classList.remove('active');
    btnFitMode.title = '后台托管会话，自动适配当前屏幕尺寸';
    return;
  }
  const locked = isHostWidthLocked(p);
  btnFitMode.disabled = readOnly && locked;
  btnFitMode.textContent = locked ? '电脑宽' : '适配本屏';
  btnFitMode.classList.toggle('active', !locked);
  btnFitMode.title = readOnly && locked
    ? '只读模式下已锁定电脑原始宽度，无法调整电脑终端尺寸'
    : (locked
      ? '当前锁定电脑原始宽度（可横向滑动），不改变电脑终端布局；点击可切换适配本屏'
      : '当前正在同步本屏宽度到电脑终端（退出自动恢复）；点击可恢复锁定电脑原始宽度');
}

function sendPtyResizeNow(p, forceSend = false) {
  if (!p || tabPanes.get(p.pid) !== p || String(currentPid) !== p.pid) return;
  if (p.ptyResizeTimer) { clearTimeout(p.ptyResizeTimer); p.ptyResizeTimer = null; }
  if (readOnly || isHostWidthLocked(p)) return;
  const dimsChanged = forceSend || p.lastCols !== p.term.cols || p.lastRows !== p.term.rows;
  if (dimsChanged && p.term.cols > 0 && p.term.rows > 0 && p.ws && p.ws.readyState === WebSocket.OPEN) {
    p.ws.send(JSON.stringify({
      type: 'resize',
      cols: p.term.cols,
      rows: p.term.rows,
      force: !p.hostHeadless
    }));
    p.lastCols = p.term.cols;
    p.lastRows = p.term.rows;
  }
}
function applyResize(forceSend = false, stickyMs = 1500, debouncePtyMs = 0) {
  const p = activePane();
  if (!p || tabPanes.get(p.pid) !== p || !p.el) return;
  const locked = isHostWidthLocked(p);
  // Guard against transient 0x0 / tiny container sizes only for FitAddon auto-fit mode;
  // host-locked mode uses exact hostCols x hostRows regardless of transient WebView layout.
  if (!locked && (p.el.clientWidth < 32 || p.el.clientHeight < 20)) return;
  if (p.stopTouchMomentum) p.stopTouchMomentum();
  const shouldStayBottom = p.followBottom || (Date.now() < p.stickBottomUntil);
  const buf = p.term.buffer && p.term.buffer.active;
  const savedDistFromBottom = (!shouldStayBottom && buf) ? Math.max(0, buf.baseY - buf.viewportY) : -1;

  if (p.resizeUnlockRaf) { cancelAnimationFrame(p.resizeUnlockRaf); p.resizeUnlockRaf = null; }
  if (p.stickScrollRaf) { cancelAnimationFrame(p.stickScrollRaf); p.stickScrollRaf = null; }
  if (p.stickScrollTimer) { clearTimeout(p.stickScrollTimer); p.stickScrollTimer = null; }
  if (p.stickScrollTimer2) { clearTimeout(p.stickScrollTimer2); p.stickScrollTimer2 = null; }

  p.el.classList.toggle('host-locked', locked);
  updateFitModeButton();

  p.isResizing = true;
  try {
    if (locked) {
      if (p.ptyResizeTimer) { clearTimeout(p.ptyResizeTimer); p.ptyResizeTimer = null; }
      if (p.hostCols > 0 && p.hostRows > 0) {
        if (p.term.cols !== p.hostCols || p.term.rows !== p.hostRows) {
          p.term.resize(p.hostCols, p.hostRows);
        }
      }
    } else {
      if (p.el.scrollLeft !== 0) p.el.scrollLeft = 0;
      if (p.el.scrollTop !== 0) p.el.scrollTop = 0;
      // Fit xterm canvas immediately in the current layout frame so shrinking the viewport
      // never briefly clips to the top rows of the previous taller canvas.
      p.fitAddon.fit();
      // Guard against fractional char-width rounding clipping the rightmost column on narrow viewports.
      const screenEl = p.el.querySelector('.xterm-screen');
      if (screenEl && p.el.clientWidth > 0 && screenEl.offsetWidth > p.el.clientWidth && p.term.cols > 20) {
        p.term.resize(p.term.cols - 1, p.term.rows);
      }
      if (debouncePtyMs > 0 && !forceSend) {
        if (p.ptyResizeTimer) clearTimeout(p.ptyResizeTimer);
        p.ptyResizeTimer = setTimeout(() => {
          p.ptyResizeTimer = null;
          sendPtyResizeNow(p, false);
        }, debouncePtyMs);
      } else {
        sendPtyResizeNow(p, forceSend);
      }
    }
    if (shouldStayBottom) {
      p.followBottom = true;
      p.stickBottomUntil = Math.max(p.stickBottomUntil, Date.now() + stickyMs);
      p.scrollToBottom();
      p.stickScrollRaf = requestAnimationFrame(() => {
        p.stickScrollRaf = null;
        if (tabPanes.get(p.pid) !== p) return;
        if (p.followBottom || Date.now() < p.stickBottomUntil) p.scrollToBottom();
      });
      p.stickScrollTimer = setTimeout(() => {
        p.stickScrollTimer = null;
        if (tabPanes.get(p.pid) !== p) return;
        if (p.followBottom || Date.now() < p.stickBottomUntil) p.scrollToBottom();
      }, 160);
      p.stickScrollTimer2 = setTimeout(() => {
        p.stickScrollTimer2 = null;
        if (tabPanes.get(p.pid) !== p) return;
        if (p.followBottom || Date.now() < p.stickBottomUntil) p.scrollToBottom();
      }, 450);
    } else if (savedDistFromBottom >= 0 && p.term.buffer && p.term.buffer.active) {
      const targetLine = Math.max(0, p.term.buffer.active.baseY - savedDistFromBottom);
      p.term.scrollToLine(targetLine);
    }
  } finally {
    if (p.resizeGuardTimer) { clearTimeout(p.resizeGuardTimer); p.resizeGuardTimer = null; }
    p.resizeUnlockRaf = requestAnimationFrame(() => {
      p.resizeUnlockRaf = null;
      if (tabPanes.get(p.pid) !== p) return;
      p.isResizing = false;
      if (p.followBottom || Date.now() < p.stickBottomUntil) {
        p.scrollToBottom();
      } else if (savedDistFromBottom >= 0 && p.term.buffer && p.term.buffer.active) {
        const targetLine = Math.max(0, p.term.buffer.active.baseY - savedDistFromBottom);
        if (Math.abs(p.term.buffer.active.viewportY - targetLine) > 1) {
          p.term.scrollToLine(targetLine);
        }
      }
      p.updateFollow(false);
    });
  }
}
function scheduleResize() {
  // Fit locally immediately (0ms visual lag) while debouncing the ConPTY resize frame by 80ms.
  applyResize(false, 1500, 80);
}
window.wtMirrorPrepareIme = function() {
  markResizeStart(2000);
};
window.wtMirrorOnImeSettled = function() {
  applyResize(false, 2000, 0);
};
window.addEventListener('scroll', () => {
  if (window.scrollY !== 0 || window.scrollX !== 0) {
    window.scrollTo(0, 0);
  }
}, { passive: true });
window.addEventListener('resize', () => { syncMobileLayoutClass(); scheduleResize(); });
if (window.visualViewport) {
  window.visualViewport.addEventListener('resize', scheduleResize);
  window.visualViewport.addEventListener('scroll', () => {
    if (document.documentElement.scrollTop !== 0) document.documentElement.scrollTop = 0;
    if (document.body.scrollTop !== 0) document.body.scrollTop = 0;
    const p = activePane();
    if (p && (p.followBottom || Date.now() < p.stickBottomUntil)) {
      p.scrollToBottom();
    }
  });
}
if (typeof ResizeObserver !== 'undefined') {
  new ResizeObserver(scheduleResize).observe(termWrap);
}
window.wtMirrorSendInput = function(str) {
  if (typeof str !== 'string' || !str) return false;
  const ok = sendBytes(enc.encode(str));
  if (ok) focusActiveTerm();
  return !!ok;
};
window.wtMirrorRelease = function() {
  for (const p of tabPanes.values()) {
    if (p.ws && p.ws.readyState === WebSocket.OPEN) {
      try { p.ws.send(JSON.stringify({ type: 'restore_size' })); } catch {}
    }
  }
};
window.addEventListener('pagehide', window.wtMirrorRelease);

function switchTab(pid) {
  pid = String(pid);
  const prevPane = activePane();
  if (prevPane && prevPane.pid !== pid) {
    if (prevPane.ptyResizeTimer) { clearTimeout(prevPane.ptyResizeTimer); prevPane.ptyResizeTimer = null; }
    if (prevPane.stopTouchMomentum) prevPane.stopTouchMomentum();
    if (prevPane.ws && prevPane.ws.readyState === WebSocket.OPEN) {
      // Release resize lock on the tab we are leaving so office WT restores it immediately.
      try { prevPane.ws.send(JSON.stringify({ type: 'restore_size' })); } catch {}
    }
    if (!prevPane.hostHeadless) {
      prevPane.fitLocalWidth = false;
      prevPane.lastCols = 0;
      prevPane.lastRows = 0;
    }
    // On mobile/embedded connections (often over cellular/relay), keep only the active tab's WS
    // alive so background tabs never consume bandwidth or stall switching.
    if (isMobile) {
      if (prevPane.reconnectTimer) { clearTimeout(prevPane.reconnectTimer); prevPane.reconnectTimer = null; }
      if (prevPane.ws) {
        const oldWs = prevPane.ws;
        prevPane.ws = null;
        try { oldWs.onclose = null; oldWs.close(); } catch {}
      }
      prevPane.hasLoaded = false;
    }
  }
  currentPid = pid;
  const pane = getOrCreatePane(pid);
  for (const [k, p] of tabPanes.entries()) {
    p.el.classList.toggle('active', k === pid);
  }
  renderTabs();
  updateRetryBanner();
  const s = sessions.find(x => String(x.pid) === pid);
  if (s) {
    document.title = displayTitle(s) + ' - iFlyTerm';
  }
  if (!pane.ws || pane.ws.readyState === WebSocket.CLOSED) {
    connectPane(pane, pane.hasLoaded);
  } else {
    setStatus(pane.statusText, pane.statusKind);
  }
  requestAnimationFrame(() => {
    if (String(currentPid) !== pane.pid || tabPanes.get(pane.pid) !== pane) return;
    ensurePaneWebgl(pane);
    applyResize(true);
    pane.term.refresh(0, pane.term.rows - 1);
    if (pane.followBottom) {
      pane.scrollToBottom();
    }
    setBottomFabVisible(!pane.followBottom, true);
    if (!isMobile) {
      pane.term.focus();
    }
  });
}

function scheduleReconnect(pane) {
  if (pane.reconnectTimer) { clearTimeout(pane.reconnectTimer); pane.reconnectTimer = null; }
  if (remoteExpired || !tabPanes.has(pane.pid)) return;
  if (document.hidden) {
    setPaneStatus(pane, '已暂停（切回标签自动重连）', 'warn');
    return;
  }
  const delay = Math.min(1000 * Math.pow(2, pane.reconnectAttempt), 15000);
  pane.reconnectAttempt++;
  setPaneStatus(pane, '重连中...', 'warn');
  if (String(currentPid) === pane.pid) updateRetryBanner();
  pane.reconnectTimer = setTimeout(() => {
    pane.reconnectTimer = null;
    if (document.hidden) {
      setPaneStatus(pane, '已暂停（切回标签自动重连）', 'warn');
      return;
    }
    if (!remoteExpired && tabPanes.has(pane.pid) && (!pane.ws || pane.ws.readyState === WebSocket.CLOSED)) {
      connectPane(pane, pane.hasLoaded);
    }
  }, delay);
}

function connectPane(pane, keepScrollback = false) {
  if (remoteExpired) return;
  if (pane.reconnectTimer) { clearTimeout(pane.reconnectTimer); pane.reconnectTimer = null; }
  if (pane.ws) {
    const oldWs = pane.ws;
    pane.ws = null;
    try { oldWs.onclose = null; oldWs.close(); } catch {}
  }
  pane.infoReceived = false;
  if (pane.ptyResizeTimer) { clearTimeout(pane.ptyResizeTimer); pane.ptyResizeTimer = null; }
  if (pane.fitLocalWidth !== null && !pane.hostHeadless) {
    // Preserve user's explicit fit-width choice across reconnects; default to host-locked when unset.
    pane.fitLocalWidth = pane.userFitPref !== null ? pane.userFitPref : false;
    pane.lastCols = 0;
    pane.lastRows = 0;
  }
  const useDeltaSeq = keepScrollback && pane.lastSeq > 0;
  if (!useDeltaSeq) {
    if (pane.stopTouchMomentum) pane.stopTouchMomentum(false);
    pane.term.reset();
    if (!keepScrollback) {
      pane.reconnectAttempt = 0;
      pane.lastSeq = 0;
    }
    pane.followBottom = true;
    pane.stickBottomUntil = Date.now() + 900;
    pane.lastCols = 0;
    pane.lastRows = 0;
  }
  setPaneStatus(pane, keepScrollback ? '重连中...' : '连接中...', 'warn');
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  const snapParam = useDeltaSeq
    ? ('&last_seq=' + encodeURIComponent(String(pane.lastSeq)))
    : ('&snap_kb=' + (isMobile ? '256' : (keepScrollback ? '512' : '1536')));
  const url = proto + '//' + location.host + '/ws?pid=' + encodeURIComponent(pane.pid)
    + '&readonly=' + (readOnly ? '1' : '0')
    + snapParam;
  const sock = new WebSocket(url);
  sock.binaryType = 'arraybuffer';
  pane.ws = sock;

  sock.onopen = () => {
    if (pane.ws !== sock) return;
    pane.reconnectAttempt = 0;
    pane.hasLoaded = true;
    pane.everLoaded = true;
    if (remoteOffline503) setRemoteOffline503(false);
    setPaneStatus(pane, readOnly ? '● 只读中' : '● 已连接', readOnly ? 'warn' : 'ok');
    if (String(currentPid) === pane.pid) {
      updateRetryBanner();
      // Wait for initial 'info' frame before deciding whether to send PTY resize so desktop tabs
      // are never shrunk before we know hostHeadless/hostCols/hostRows.
      if (pane.infoReceived) {
        applyResize(!isHostWidthLocked(pane));
      } else {
        updateFitModeButton();
      }
      if (!isMobile && document.activeElement !== imeInput) pane.term.focus();
    }
  };
  sock.onmessage = ev => {
    if (pane.ws !== sock) return;
    if (ev.data instanceof ArrayBuffer) {
      pane.term.write(new Uint8Array(ev.data));
    } else if (typeof ev.data === 'string') {
      try {
        const msg = JSON.parse(ev.data);
        if (typeof msg.seq === 'number' && msg.seq > pane.lastSeq) {
          pane.lastSeq = msg.seq;
        }
        if (msg.type === 'info' && msg.data) {
          altMouseCapableByPid[String(msg.data.pid)] = !!msg.data.alt_mouse_capable;
          pane.infoReceived = true;
          pane.hostHeadless = !!msg.data.headless;
          if (msg.data.cols > 0) pane.hostCols = msg.data.cols;
          if (msg.data.rows > 0) pane.hostRows = msg.data.rows;
          const infoSeq = Number(msg.data.current_seq || msg.data.last_seq || msg.data.seq || 0);
          if (Number.isFinite(infoSeq) && infoSeq > pane.lastSeq) pane.lastSeq = infoSeq;
          if (pane.fitLocalWidth === null) {
            pane.fitLocalWidth = pane.hostHeadless ? true : (pane.userFitPref !== null ? pane.userFitPref : false);
          } else if (!pane.hostHeadless && pane.userFitPref !== null) {
            pane.fitLocalWidth = pane.userFitPref;
          }
          if (String(currentPid) === pane.pid) {
            applyResize(!isHostWidthLocked(pane));
          } else if (isHostWidthLocked(pane) && pane.hostCols > 0 && pane.hostRows > 0) {
            pane.el.classList.add('host-locked');
            if (pane.term.cols !== pane.hostCols || pane.term.rows !== pane.hostRows) {
              pane.term.resize(pane.hostCols, pane.hostRows);
            }
          }
          if (msg.data.title && msg.data.title.toLowerCase() !== (msg.data.shell || '').toLowerCase()) {
            liveTitles[msg.data.pid] = msg.data.title;
            if (String(currentPid) === pane.pid) {
              document.title = msg.data.title + ' - iFlyTerm';
            }
            renderTabs();
          }
          if (msg.data.auto_retry) {
            applyRetryState(msg.data.pid, msg.data.auto_retry);
          }
        } else if (msg.type === 'resync') {
          const rSeq = Number(msg.seq || msg.last_seq || 0);
          if (Number.isFinite(rSeq) && rSeq > 0) pane.lastSeq = rSeq;
          pane.term.reset();
          pane.term.write('\x1b[?2026l\x1b[0m');
          if (typeof msg.data_b64 === 'string' && msg.data_b64) {
            try {
              const bin = atob(msg.data_b64);
              const bytes = new Uint8Array(bin.length);
              for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
              pane.term.write(bytes);
            } catch {
              if (typeof msg.data === 'string' && msg.data) pane.term.write(msg.data);
            }
          } else if (typeof msg.data === 'string' && msg.data) {
            pane.term.write(msg.data);
          }
        } else if (msg.type === 'seq') {
          if (typeof msg.last_seq === 'number' && msg.last_seq > pane.lastSeq) {
            pane.lastSeq = msg.last_seq;
          }
        } else if (msg.type === 'size' && msg.cols > 0 && msg.rows > 0) {
          pane.hostCols = msg.cols;
          pane.hostRows = msg.rows;
          if (!pane.hostHeadless && pane.fitLocalWidth) {
            // Host reclaimed its desktop viewport size (e.g. local keyboard input or window resize).
            pane.fitLocalWidth = false;
            pane.lastCols = 0;
            pane.lastRows = 0;
            setPaneStatus(pane, readOnly ? '● 只读中' : '● 已锁定电脑宽', readOnly ? 'warn' : 'ok');
          }
          if (isHostWidthLocked(pane)) {
            if (String(currentPid) === pane.pid) {
              applyResize(false);
            } else {
              pane.el.classList.add('host-locked');
              if (pane.term.cols !== msg.cols || pane.term.rows !== msg.rows) {
                pane.term.resize(msg.cols, msg.rows);
              }
            }
          }
        } else if (msg.type === 'title' && msg.title) {
          liveTitles[msg.pid] = msg.title;
          if (String(msg.pid) === String(currentPid)) {
            document.title = msg.title + ' - iFlyTerm';
          }
          renderTabs();
        } else if (msg.type === 'retry_state') {
          applyRetryState(msg.pid, msg.data);
        }
      } catch {}
    }
  };
  sock.onerror = () => {
    if (pane.ws !== sock) return;
    setPaneStatus(pane, '连接异常', 'err');
  };
  sock.onclose = ev => {
    if (pane.ws !== sock) return;
    pane.ws = null;
    if (remoteExpired || !tabPanes.has(pane.pid)) return;
    const closeCode = ev && typeof ev.code === 'number' ? ev.code : 1006;
    // Quickly probe session/tabs to distinguish 401 expiry, 503 PC offline, and normal tab exit.
    setTimeout(async () => {
      if (remoteExpired) return;
      if (remoteWebSession && (closeCode === 1006 || closeCode === 1008 || closeCode === 1011)) {
        const st = await probeRemoteWebSessionTerminal();
        if (st === 401 || remoteExpired) {
          handleRemoteExpired401();
          return;
        }
      }
      try {
        const res = await remoteFetch('/api/sessions');
        if (remoteExpired) return;
        if (res.ok) {
          const latest = await res.json();
          const stillAlive = latest.some(s => String(s.pid) === pane.pid);
          if (!stillAlive) {
            handleSessionGone(pane.pid, latest);
            return;
          }
        }
      } catch {}
      if (!remoteExpired && tabPanes.has(pane.pid) && (!pane.ws || pane.ws.readyState === WebSocket.CLOSED)) {
        if (!isMobile || String(currentPid) === pane.pid) {
          scheduleReconnect(pane);
        }
      }
    }, 250);
  };
}

function pickNeighborPid(removedPid, latestList) {
  const oldIdx = sessions.findIndex(s => String(s.pid) === String(removedPid));
  if (!latestList || latestList.length === 0) return null;
  if (oldIdx < 0) return String(latestList[0].pid);
  // Prefer next tab at same index; if closing the last tab, switch to previous tab.
  const targetIdx = Math.min(oldIdx, latestList.length - 1);
  return String(latestList[targetIdx].pid);
}

function handleSessionGone(gonePid, latestList) {
  gonePid = String(gonePid);
  const wasActive = String(currentPid) === gonePid;
  const nextPid = wasActive ? pickNeighborPid(gonePid, latestList) : currentPid;
  disposePane(gonePid);
  delete liveTitles[gonePid];
  delete retryStates[gonePid];
  delete altMouseCapableByPid[gonePid];
  sessions = latestList || sessions.filter(s => String(s.pid) !== gonePid);
  if (wasActive) {
    currentPid = null;
    updateRetryBanner();
    if (nextPid && sessions.some(s => String(s.pid) === String(nextPid))) {
      switchTab(nextPid);
      return;
    }
    document.title = 'iFlyTerm 终端';
    setStatus('无活跃标签', '');
    setBottomFabVisible(false);
  }
  renderTabs();
}

async function closeTabWithConfirm(s) {
  const title = displayTitle(s);
  if (!confirm('确认关闭标签「' + title + '」吗？\n\n这会结束电脑上该标签页的终端进程（PID ' + s.pid + '）。')) {
    focusActiveTerm();
    return;
  }
  const pid = String(s.pid);
  setStatus('正在关闭标签...', 'warn');
  try {
    const res = await remoteFetch('/api/sessions?pid=' + encodeURIComponent(pid), { method: 'DELETE' });
    if (!res.ok && res.status !== 204) {
      setStatus('关闭失败', 'err');
      return;
    }
    const latestRes = await remoteFetch('/api/sessions');
    const latest = latestRes.ok ? await latestRes.json() : sessions.filter(x => String(x.pid) !== pid);
    handleSessionGone(pid, latest);
  } catch {
    setStatus('关闭异常', 'err');
  }
}

async function refreshSessions(autoConnect = false, selectPid = null) {
  if (remoteExpired) return;
  try {
    const res = await remoteFetch('/api/sessions');
    if (remoteExpired) return;
    if (res.status === 503 && remoteWebSession) {
      setStatus('目标电脑离线/重连中', 'warn');
      return;
    }
    if (!res.ok) { setStatus('鉴权失败', 'err'); return; }
    const latest = await res.json();
    const liveSet = new Set();
    for (const s of latest) {
      const spid = String(s.pid);
      liveSet.add(spid);
      altMouseCapableByPid[spid] = !!s.alt_mouse_capable;
      if (s.title && s.title.toLowerCase() !== (s.shell || '').toLowerCase()) {
        liveTitles[s.pid] = s.title;
      }
      const existingPane = tabPanes.get(spid);
      const hasOpenWs = !!(existingPane && existingPane.ws && existingPane.ws.readyState === WebSocket.OPEN);
      if (s.auto_retry && s.auto_retry.status && s.auto_retry.status !== 'idle') {
        if (!hasOpenWs || !retryStates[spid]) retryStates[spid] = s.auto_retry;
      } else if (!hasOpenWs) {
        delete retryStates[spid];
      }
    }
    let activeNeighbor = null;
    for (const [pid, pane] of Array.from(tabPanes.entries())) {
      if (liveSet.has(pid)) {
        pane.missedPolls = 0;
      } else {
        pane.missedPolls++;
        const missingInitial = !pane.everLoaded && (!pane.ws || pane.ws.readyState !== WebSocket.OPEN);
        if ((pane.missedPolls >= 2 || missingInitial) && (!pane.ws || pane.ws.readyState !== WebSocket.OPEN)) {
          if (String(currentPid) === pid) {
            activeNeighbor = pickNeighborPid(pid, latest);
            currentPid = null;
          }
          disposePane(pid);
          delete liveTitles[pid];
          delete retryStates[pid];
          delete altMouseCapableByPid[pid];
        }
      }
    }
    sessions = latest;
    if (selectPid && liveSet.has(String(selectPid))) {
      switchTab(String(selectPid));
      return;
    }
    if (activeNeighbor && liveSet.has(activeNeighbor)) {
      switchTab(activeNeighbor);
      return;
    }
    renderTabs();
    if ((autoConnect || !currentPid) && sessions.length > 0) {
      switchTab(String(sessions[0].pid));
    } else if (sessions.length === 0) {
      document.title = 'iFlyTerm 终端';
      setStatus('无活跃标签', '');
      setBottomFabVisible(false);
    }
  } catch (e) {
    setStatus('网络波动', 'warn');
  }
}

btnNewTab.onclick = async () => {
  btnNewTab.blur();
  btnNewTab.disabled = true;
  if (btnMobileNewTab) btnMobileNewTab.disabled = true;
  setStatus('正在新建标签...', 'warn');
  try {
    const cur = sessions.find(x => String(x.pid) === String(currentPid));
    const cwd = cur ? cur.cwd : '';
    const res = await remoteFetch('/api/sessions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cwd })
    });
    if (!res.ok) {
      const errText = await res.text();
      setStatus('新建失败: ' + errText, 'err');
      return;
    }
    const created = await res.json();
    await refreshSessions(false, created.pid);
  } catch (e) {
    setStatus('新建异常', 'err');
  } finally {
    btnNewTab.disabled = false;
    if (btnMobileNewTab) btnMobileNewTab.disabled = false;
  }
};
if (mobileTabSelect) {
  mobileTabSelect.onchange = () => {
    const pid = mobileTabSelect.value;
    mobileTabSelect.blur();
    if (pid) switchTab(pid);
  };
}
if (btnMobileNewTab) {
  btnMobileNewTab.onclick = () => { btnMobileNewTab.blur(); btnNewTab.onclick(); };
}
if (btnMobileCloseTab) {
  btnMobileCloseTab.onclick = () => {
    btnMobileCloseTab.blur();
    const cur = sessions.find(x => String(x.pid) === String(currentPid));
    if (cur) closeTabWithConfirm(cur);
  };
}

btnRetryNow.onclick = () => {
  btnRetryNow.blur();
  if (remoteOffline503 && remoteWebSession) {
    refreshSessions(false);
    const p = activePane();
    if (p && (!p.ws || p.ws.readyState === WebSocket.CLOSED)) {
      connectPane(p, p.hasLoaded);
    }
    return;
  }
  const p = activePane();
  if (!p) return;
  if ((!retryStates[p.pid] || retryStates[p.pid].status === 'idle') && (!p.ws || p.ws.readyState !== WebSocket.OPEN)) {
    connectPane(p, p.hasLoaded);
    return;
  }
  if (readOnly) {
    setPaneStatus(p, '只读中（点「只读中」恢复输入）', 'warn');
    return;
  }
  if (p.ws && p.ws.readyState === WebSocket.OPEN) {
    p.ws.send(JSON.stringify({ type: 'retry_now' }));
  }
  focusActiveTerm();
};
btnRetryCancel.onclick = () => {
  btnRetryCancel.blur();
  const p = activePane();
  if (!p) return;
  const st = retryStates[p.pid];
  if (st && st.status === 'retrying') {
    delete retryStates[p.pid];
    updateRetryBanner();
    focusActiveTerm();
    return;
  }
  if (!readOnly && p.ws && p.ws.readyState === WebSocket.OPEN) {
    p.ws.send(JSON.stringify({ type: 'retry_cancel' }));
  }
  delete retryStates[p.pid];
  updateRetryBanner();
  focusActiveTerm();
};
if (btnRetryDisable) {
  btnRetryDisable.onclick = async () => {
    btnRetryDisable.blur();
    const p = activePane();
    if (readOnly) {
      if (p) setPaneStatus(p, '只读中（点「只读中」恢复输入）', 'warn');
      return;
    }
    btnRetryDisable.disabled = true;
    try {
      const resp = await remoteFetch('/api/agy/auto-retry/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: false })
      });
      if (resp.ok) {
        if (p) {
          applyRetryState(p.pid, null);
          setPaneStatus(p, '已关闭全局自动重试（可在偏好设置重新开启）', 'ok');
        }
      } else if (p) {
        setPaneStatus(p, '关闭自动重试失败（HTTP ' + resp.status + '）', 'err');
      }
    } catch (_) {
      if (p) setPaneStatus(p, '关闭自动重试失败，请检查网络连接', 'err');
    } finally {
      btnRetryDisable.disabled = false;
      focusActiveTerm();
    }
  };
}

['pointerdown', 'pointerup', 'pointercancel', 'touchstart', 'touchmove', 'touchend', 'touchcancel'].forEach(evName => {
  btnBottom.addEventListener(evName, e => {
    e.stopPropagation();
    if (evName === 'pointerdown' || evName === 'touchstart') {
      keepBottomFabAwake(false);
    } else if (
      evName === 'touchend' ||
      evName === 'touchcancel' ||
      evName === 'pointercancel' ||
      (evName === 'pointerup' && e.pointerType !== 'mouse')
    ) {
      keepBottomFabAwake(true);
    }
  }, { passive: true });
});
btnBottom.addEventListener('pointerenter', e => {
  if (e.pointerType === 'mouse') keepBottomFabAwake(false);
});
btnBottom.addEventListener('pointerleave', e => {
  if (e.pointerType === 'mouse') keepBottomFabAwake(true);
});
btnBottom.onclick = e => {
  if (e) {
    e.preventDefault();
    e.stopPropagation();
  }
  btnBottom.blur();
  setBottomFabVisible(false);
  const p = activePane();
  if (p) {
    if (p.stopTouchMomentum) p.stopTouchMomentum();
    p.isResizing = false;
    p.followBottom = true;
    p.stickBottomUntil = Date.now() + 900;
    p.scrollToBottom();
    // Avoid calling p.term.focus() on mobile/embedded: focusing xterm's hidden textarea
    // pops up the soft keyboard and causes an immediate IME resize/scroll jump.
    if (!isMobile) {
      p.term.focus();
    }
  }
};
document.getElementById('btnRefresh').onclick = e => { e.currentTarget.blur(); refreshSessions(false); focusActiveTerm(); };
btnRO.onclick = () => {
  btnRO.blur();
  readOnly = !readOnly;
  btnRO.textContent = readOnly ? '只读中' : '交互中';
  btnRO.classList.toggle('active', readOnly);
  let activeReset = false;
  for (const p of tabPanes.values()) {
    if (readOnly && !p.hostHeadless && p.fitLocalWidth) {
      if (p.ptyResizeTimer) { clearTimeout(p.ptyResizeTimer); p.ptyResizeTimer = null; }
      p.fitLocalWidth = false;
      p.lastCols = 0;
      p.lastRows = 0;
      if (String(currentPid) === p.pid) {
        activeReset = true;
      } else {
        p.el.classList.add('host-locked');
        if (p.hostCols > 0 && p.hostRows > 0 && (p.term.cols !== p.hostCols || p.term.rows !== p.hostRows)) {
          p.term.resize(p.hostCols, p.hostRows);
        }
      }
    }
    if (p.ws && p.ws.readyState === WebSocket.OPEN) {
      p.ws.send(JSON.stringify({ type: 'readonly', value: readOnly }));
      setPaneStatus(p, readOnly ? '● 只读中' : '● 已连接', readOnly ? 'warn' : 'ok');
    }
  }
  if (activeReset) {
    applyResize(false);
  } else {
    updateFitModeButton();
  }
  if (!isMobile) focusActiveTerm();
};
if (btnOpenDesktop) {
  btnOpenDesktop.onclick = async () => {
    btnOpenDesktop.blur();
    const p = activePane();
    if (!p || !p.pid) return;
    btnOpenDesktop.disabled = true;
    try {
      const res = await remoteFetch('/api/sessions/open-terminal', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ pid: Number(p.pid) })
      });
      if (!res.ok) {
        const msg = (remoteWebSession && (res.status === 403 || res.status === 404))
          ? '公网中转网页暂不支持此项高敏感操作，请在手机 App 或本机操作'
          : ((await res.text()).trim() || ('HTTP ' + res.status));
        setPaneStatus(p, '桌面显示失败: ' + msg, 'err');
      } else {
        const prevText = p.statusText;
        const prevKind = p.statusKind;
        setPaneStatus(p, '● 已在电脑桌面终端打开', 'ok');
        setTimeout(() => {
          if (tabPanes.get(p.pid) === p && p.statusText === '● 已在电脑桌面终端打开') {
            setPaneStatus(p, prevText || (readOnly ? '● 只读中' : '● 已连接'), prevKind || (readOnly ? 'warn' : 'ok'));
          }
        }, 2500);
      }
    } catch (e) {
      setPaneStatus(p, '桌面显示失败: ' + e.message, 'err');
    } finally {
      btnOpenDesktop.disabled = false;
    }
  };
}
btnFitMode.onclick = () => {
  btnFitMode.blur();
  const p = activePane();
  if (!p || p.hostHeadless || !p.infoReceived) return;
  const nextFitLocal = !p.fitLocalWidth;
  if (nextFitLocal && readOnly) {
    setPaneStatus(p, '只读中无法调整电脑终端宽度', 'warn');
    updateFitModeButton();
    return;
  }
  p.fitLocalWidth = nextFitLocal;
  p.userFitPref = nextFitLocal;
  if (!nextFitLocal) {
    p.lastCols = 0;
    p.lastRows = 0;
    if (p.ws && p.ws.readyState === WebSocket.OPEN) {
      try { p.ws.send(JSON.stringify({ type: 'restore_size' })); } catch {}
    }
    setPaneStatus(p, readOnly ? '● 只读中' : '● 已锁定电脑宽', readOnly ? 'warn' : 'ok');
  } else {
    setPaneStatus(p, '● 已适配本屏', 'warn');
  }
  applyResize(nextFitLocal);
  if (!isMobile) focusActiveTerm();
};
document.getElementById('btnFontDec').onclick = e => {
  e.currentTarget.blur();
  setTermFontSize(fontSize - 1, { persist: true, debounceMs: 0 });
  if (!isMobile) focusActiveTerm();
};
document.getElementById('btnFontInc').onclick = e => {
  e.currentTarget.blur();
  setTermFontSize(fontSize + 1, { persist: true, debounceMs: 0 });
  if (!isMobile) focusActiveTerm();
};
const btnRefit = document.getElementById('btnRefit');
if (btnRefit) {
  btnRefit.onclick = e => {
    e.currentTarget.blur();
    refitActivePane();
    if (!isMobile) focusActiveTerm();
  };
}
btnToggleKeys.onclick = () => {
  btnToggleKeys.blur();
  const hidden = mobilebar.classList.toggle('hidden');
  btnToggleKeys.classList.toggle('active', !hidden);
  applyResize();
  focusActiveTerm();
};

document.querySelectorAll('.keyrow button').forEach(btn => {
  btn.onclick = async () => {
    btn.blur();
    const mod = btn.dataset.mod;
    if (mod === 'ctrl' || mod === 'alt') {
      const now = Date.now();
      const prev = stickyMods[mod] || 0;
      if (prev === 0) {
        stickyMods[mod] = 1;
      } else if (prev === 1) {
        stickyMods[mod] = (now - (stickyLastTap[mod] || 0) <= 450) ? 2 : 0;
      } else {
        stickyMods[mod] = 0;
      }
      stickyLastTap[mod] = now;
      syncStickyModButtons();
      focusActiveTerm();
      return;
    }
    if (btn.dataset.action === 'paste') {
      try {
        if (navigator.clipboard && typeof navigator.clipboard.readText === 'function') {
          const clip = await navigator.clipboard.readText();
          if (clip) {
            sendBytes(enc.encode(clip));
            focusActiveTerm();
            return;
          }
        }
      } catch {}
      if (imeInput) {
        imeInput.focus();
        setStatus('请长按下方输入框粘贴发送', 'warn');
      }
      return;
    }
    const seq = btn.dataset.seq;
    if (seq !== undefined) {
      const out = applyStickyModifiers(seq);
      sendBytes(enc.encode(out));
      focusActiveTerm();
    }
  };
});
document.getElementById('btnSendText').onclick = e => {
  e.currentTarget.blur();
  if (imeInput.value && sendBytes(enc.encode(imeInput.value))) { imeInput.value = ''; }
};
document.getElementById('btnSendLine').onclick = e => {
  e.currentTarget.blur();
  if (sendBytes(enc.encode(imeInput.value + '\r'))) { imeInput.value = ''; }
};
imeInput.addEventListener('focus', () => {
  const p = activePane();
  if (p && (p.followBottom || Date.now() < p.stickBottomUntil)) {
    p.stickBottomUntil = Math.max(p.stickBottomUntil, Date.now() + 2000);
    p.scrollToBottom();
  }
  if (document.documentElement.scrollTop !== 0) document.documentElement.scrollTop = 0;
  if (document.body.scrollTop !== 0) document.body.scrollTop = 0;
});
imeInput.addEventListener('blur', () => {
  const p = activePane();
  if (p && (p.followBottom || Date.now() < p.stickBottomUntil)) {
    p.stickBottomUntil = Math.max(p.stickBottomUntil, Date.now() + 1400);
  }
});
imeInput.addEventListener('keydown', e => {
  if (e.key === 'Enter' && !e.isComposing) {
    e.preventDefault();
    if (sendBytes(enc.encode(imeInput.value + '\r'))) { imeInput.value = ''; }
  }
});

probeRemoteWebSessionTerminal().finally(() => {
  if (remoteExpired) return;
  if (initialPidParam) {
    switchTab(initialPidParam);
    refreshSessions(false, null);
  } else {
    refreshSessions(true, null);
  }
  sessionsPollTimer = setInterval(() => {
    if (remoteExpired) return;
    if (remoteWebSession) renderRemoteWebToolbar();
    refreshSessions(false);
  }, 5000);
});
</script>
</body>
</html>`

// webSeqTracker tracks raw unfiltered broker output byte offsets for a /ws session
// and throttles {"type":"seq","last_seq":...} updates to the browser so delta reconnects
// always carry an up-to-date sequence number without re-appending historical output.
type webSeqTracker struct {
	mu          sync.Mutex
	curSeq      uint64
	lastSentSeq uint64
	lastSentAt  time.Time
	interval    time.Duration
	nowFn       func() time.Time
}

func newWebSeqTracker(initialSeq uint64, interval time.Duration) *webSeqTracker {
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	return &webSeqTracker{
		curSeq:      initialSeq,
		lastSentSeq: initialSeq,
		interval:    interval,
		nowFn:       time.Now,
	}
}

func (t *webSeqTracker) Advance(rawLen int) (uint64, bool) {
	if rawLen <= 0 {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.curSeq += uint64(rawLen)
	now := t.nowFn()
	if t.lastSentAt.IsZero() || now.Sub(t.lastSentAt) >= t.interval || t.curSeq-t.lastSentSeq >= 16*1024 {
		t.lastSentSeq = t.curSeq
		t.lastSentAt = now
		return t.curSeq, true
	}
	return t.curSeq, false
}

func (t *webSeqTracker) SetResync(seq uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.curSeq = seq
	t.lastSentSeq = seq
	t.lastSentAt = t.nowFn()
}

func (t *webSeqTracker) FlushDue() (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.curSeq <= t.lastSentSeq {
		return t.curSeq, false
	}
	t.lastSentSeq = t.curSeq
	t.lastSentAt = t.nowFn()
	return t.curSeq, true
}

// commitLegacySnapshotSeq advances seqTracker by the accumulated raw legacy snapshot byte count
// after writeSanitizedOut has flushed, and emits the updated seq frame immediately.
func commitLegacySnapshotSeq(seqTracker *webSeqTracker, snapRawBytes int, emitSeqWS func(uint64) error) error {
	if seqTracker == nil || snapRawBytes <= 0 {
		return nil
	}
	if seq, shouldEmit := seqTracker.Advance(snapRawBytes); shouldEmit {
		if emitSeqWS != nil {
			return emitSeqWS(seq)
		}
		return nil
	}
	if seq, due := seqTracker.FlushDue(); due && emitSeqWS != nil {
		return emitSeqWS(seq)
	}
	return nil
}

func buildWSResyncFrameJSON(seq uint64, clean []byte) ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":     "resync",
		"seq":      seq,
		"data_b64": base64.StdEncoding.EncodeToString(clean),
		"data":     string(clean),
	})
}
