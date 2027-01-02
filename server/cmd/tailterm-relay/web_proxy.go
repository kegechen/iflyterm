package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"wt-mirror/internal/relayproto"
)

func isTLSAuthRejectError(err error) bool {
	if err == nil {
		return false
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "remote error: tls:") ||
		strings.Contains(msg, "bad certificate") ||
		strings.Contains(msg, "certificate required") ||
		strings.Contains(msg, "certificate revoked") ||
		strings.Contains(msg, "certificate expired") ||
		strings.Contains(msg, "peer certificate") ||
		strings.Contains(msg, "unexpected alpn") ||
		strings.Contains(msg, "tls session resumption")
}

// tlsErrorSniffConn wraps a net.Conn (the client *tls.Conn) so any post-handshake TLS 1.3 alert
// observed by yamux's background reader is preserved even if yamux surfaces "session shutdown".
type tlsErrorSniffConn struct {
	net.Conn
	wt *activeWebTunnel
}

func (c *tlsErrorSniffConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil && isTLSAuthRejectError(err) {
		c.wt.rejectedByTLS.Store(true)
	}
	return n, err
}

func (c *tlsErrorSniffConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil && isTLSAuthRejectError(err) {
		c.wt.rejectedByTLS.Store(true)
	}
	return n, err
}

// bwLimitedWebConn wraps the WebGateway's TLS+yamux underlying net.Conn so public browser
// traffic (HTTP/SSE/uploads/downloads/WebSockets) shares the exact same per-OwnerSub split
// up/down bandwidth token buckets as direct mobile bridgePair tunnels.
type bwLimitedWebConn struct {
	net.Conn
	ctx      context.Context
	srv      *RelayServer
	ownerSub string
	poolTier string
}

func (c *bwLimitedWebConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		if werr := c.srv.waitBandwidth(c.ctx, c.ownerSub, c.poolTier, bwDirDown, n); werr != nil {
			return n, werr
		}
	}
	return n, err
}

func (c *bwLimitedWebConn) Write(p []byte) (int, error) {
	if len(p) > 0 {
		if werr := c.srv.waitBandwidth(c.ctx, c.ownerSub, c.poolTier, bwDirUp, len(p)); werr != nil {
			return 0, werr
		}
	}
	return c.Conn.Write(p)
}

type trackedWebStream struct {
	net.Conn
	wt        *activeWebTunnel
	srv       *RelayServer
	isWS      bool
	closeOnce sync.Once
}

func (ts *trackedWebStream) Close() error {
	var err error
	ts.closeOnce.Do(func() {
		err = ts.Conn.Close()
		if ts.isWS {
			ts.wt.inFlightWS.Add(-1)
		}
		if ts.wt.inFlightStreams.Add(-1) <= 0 {
			ts.wt.lastStreamClosedAt.Store(ts.srv.nowFn().UnixNano())
		}
	})
	return err
}

func (wt *activeWebTunnel) openTrackedStream(srv *RelayServer, isWS bool) (*trackedWebStream, error) {
	if !wt.isHealthy() {
		if wt.rejectedByTLS.Load() {
			return nil, errWebTunnelRejected
		}
		return nil, errWebTunnelUnavailable
	}
	if wt.inFlightStreams.Add(1) > int32(srv.cfg.MaxStreamsPerWebSession) {
		wt.inFlightStreams.Add(-1)
		return nil, errWebSessionStreamCap
	}
	if isWS {
		if wt.inFlightWS.Add(1) > int32(srv.cfg.MaxWSPerWebSession) {
			wt.inFlightWS.Add(-1)
			if wt.inFlightStreams.Add(-1) <= 0 {
				wt.lastStreamClosedAt.Store(srv.nowFn().UnixNano())
			}
			return nil, errWebSessionStreamCap
		}
	}
	sess := wt.session()
	if sess == nil {
		if isWS {
			wt.inFlightWS.Add(-1)
		}
		if wt.inFlightStreams.Add(-1) <= 0 {
			wt.lastStreamClosedAt.Store(srv.nowFn().UnixNano())
		}
		return nil, errWebTunnelUnavailable
	}
	st, err := sess.OpenStream()
	if err != nil {
		if isWS {
			wt.inFlightWS.Add(-1)
		}
		if wt.inFlightStreams.Add(-1) <= 0 {
			wt.lastStreamClosedAt.Store(srv.nowFn().UnixNano())
		}
		if wt.rejectedByTLS.Load() || isTLSAuthRejectError(err) {
			return nil, errWebTunnelRejected
		}
		return nil, errWebTunnelUnavailable
	}
	return &trackedWebStream{
		Conn: st,
		wt:   wt,
		srv:  srv,
		isWS: isWS,
	}, nil
}

// ensureTunnel acquires or lazily establishes a single healthy mTLS+yamux tunnel for this
// WebGatewaySession using per-session singleflight coordination.
// Callers MUST invoke ensureTunnel BEFORE opening streams or reading r.Body.
func (ws *WebGatewaySession) ensureTunnel(ctx context.Context) (*activeWebTunnel, error) {
	if ws.closed.Load() {
		return nil, errWebTunnelRejected
	}

	for {
		ws.dialMu.Lock()
		if ws.closed.Load() {
			ws.dialMu.Unlock()
			return nil, errWebTunnelRejected
		}
		if ws.tunnel != nil && ws.tunnel.isHealthy() {
			wt := ws.tunnel
			ws.dialMu.Unlock()
			return wt, nil
		}
		if ws.tunnel != nil && !ws.tunnel.isHealthy() {
			stale := ws.tunnel
			ws.tunnel = nil
			rejected := stale.rejectedByTLS.Load()
			ws.dialMu.Unlock()
			ws.srv.releaseWebTunnel(stale)
			if rejected {
				return nil, errWebTunnelRejected
			}
			continue
		}
		if ws.dialing != nil {
			waitCh := ws.dialing
			ws.dialMu.Unlock()
			select {
			case <-waitCh:
			case <-ctx.Done():
				return nil, errWebTunnelUnavailable
			}
			ws.dialMu.Lock()
			wt := ws.tunnel
			derr := ws.lastDialErr
			ws.dialMu.Unlock()
			if wt != nil && wt.isHealthy() {
				return wt, nil
			}
			if derr != nil {
				return nil, derr
			}
			return nil, errWebTunnelUnavailable
		}

		// Current goroutine becomes singleflight dial leader.
		waitCh := make(chan struct{})
		ws.dialing = waitCh
		ws.lastDialErr = nil
		ws.dialMu.Unlock()

		wt, err := ws.dialTunnelOnce()

		ws.dialMu.Lock()
		if err == nil && !ws.closed.Load() && wt.isHealthy() {
			ws.tunnel = wt
			ws.lastDialErr = nil
		} else {
			if err == nil {
				err = errWebTunnelRejected
			}
			ws.lastDialErr = err
		}
		ws.dialing = nil
		close(waitCh)
		closed := ws.closed.Load()
		ws.dialMu.Unlock()

		if err != nil || closed {
			if wt != nil {
				ws.srv.releaseWebTunnel(wt)
			}
			if err != nil {
				return nil, err
			}
			return nil, errWebTunnelRejected
		}
		return wt, nil
	}
}

func (ws *WebGatewaySession) dialTunnelOnce() (*activeWebTunnel, error) {
	s := ws.srv
	gw := s.webGateway
	now := s.nowFn()

	tunnelID, err := relayproto.RandomHex(16)
	if err != nil {
		return nil, errWebTunnelUnavailable
	}

	var scheduleFlush bool
	var ps *pendingSession

	s.stateMu.Lock()
	if ws.isExpired(now) || gw.isSessionRevokedLocked(ws, now) {
		s.stateMu.Unlock()
		return nil, errWebTunnelRejected
	}
	node := s.nodes[ws.NodeID]
	if node == nil {
		s.stateMu.Unlock()
		return nil, errWebTunnelUnavailable
	}
	if !s.cfg.AllowAnonymous && !s.sameOwner(node.ownerSub, ws.OwnerSub) {
		s.stateMu.Unlock()
		return nil, errWebTunnelRejected
	}

	// Enforce both existing Relay quotas and Web gateway quotas under stateMu.
	if s.webActive+s.webPending >= s.cfg.MaxWebSessions ||
		s.nodePending[ws.NodeID] >= s.cfg.MaxPendingPerNode ||
		s.totalActive+s.totalPending >= s.cfg.MaxSessions {
		s.stateMu.Unlock()
		return nil, errWebTunnelUnavailable
	}
	if ws.OwnerTier == relayproto.TierFree {
		if !s.bindings.HasNode(ws.OwnerSub, ws.NodeID, now) {
			s.stateMu.Unlock()
			return nil, errWebTunnelRejected
		}
		if s.nodeActive[ws.NodeID]+s.nodePending[ws.NodeID] >= s.cfg.PublicMaxSessionsPerNode ||
			s.userSessions[ws.OwnerSub] >= s.cfg.MaxSessionsPerUser ||
			s.publicActive+s.publicPending >= s.cfg.PublicMaxSessions ||
			s.publicWebActive+s.publicWebPending >= s.cfg.PublicMaxWebSessions ||
			s.userWebTunnels[ws.OwnerSub] >= s.cfg.MaxWebTunnelsPerFreeUser {
			s.stateMu.Unlock()
			return nil, errWebTunnelUnavailable
		}
		scheduleFlush = s.bindings.TouchLastSeen(ws.OwnerSub, ws.NodeID, now)
	} else {
		if s.nodeActive[ws.NodeID]+s.nodePending[ws.NodeID] >= s.cfg.MaxSessionsPerNode {
			s.stateMu.Unlock()
			return nil, errWebTunnelUnavailable
		}
	}

	ps = &pendingSession{
		sessionID:    tunnelID,
		nodeID:       ws.NodeID,
		ownerSub:     ws.OwnerSub,
		ownerTier:    ws.OwnerTier,
		mobileKid:    ws.MobileKid,
		mobileJTI:    ws.MobileJTI,
		mobileIAT:    ws.MobileIAT,
		mobileExp:    ws.MobileExp,
		isWeb:        true,
		webSessionID: ws.WebSessionID,
		webReadyCh:   make(chan webPendingReady, 1),
	}
	s.nodePending[ws.NodeID]++
	s.totalPending++
	s.webPending++
	if ws.OwnerTier == relayproto.TierFree {
		s.publicPending++
		s.publicWebPending++
		s.userSessions[ws.OwnerSub]++
		s.userWebTunnels[ws.OwnerSub]++
	}
	s.pending[tunnelID] = ps

	incBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "incoming",
		SessionID: tunnelID,
		Purpose:   "web",
	})
	enqueued := false
	select {
	case node.sendCh <- incBytes:
		enqueued = true
	default:
	}
	if !enqueued {
		delete(s.pending, tunnelID)
		s.decNodePendingLocked(ws.NodeID)
		if s.totalPending > 0 {
			s.totalPending--
		}
		if s.webPending > 0 {
			s.webPending--
		}
		if ws.OwnerTier == relayproto.TierFree {
			if s.publicPending > 0 {
				s.publicPending--
			}
			if s.publicWebPending > 0 {
				s.publicWebPending--
			}
			s.decUserSessionLocked(ws.OwnerSub)
			s.decUserWebTunnelLocked(ws.OwnerSub)
		}
		s.stateMu.Unlock()
		return nil, errWebTunnelUnavailable
	}

	ps.timer = time.AfterFunc(s.cfg.PendingTimeout, func() {
		s.expirePending(ps)
	})
	s.stateMu.Unlock()

	if scheduleFlush {
		s.bindings.ScheduleFlush()
	}

	pr, ok := <-ps.webReadyCh
	if !ok || pr.pcWS == nil || pr.tunnel == nil {
		return nil, errWebTunnelUnavailable
	}
	wt := pr.tunnel

	// Send "ready" control frame so PC switches /v1/data WS into binary TLS 1.3 mTLS mode.
	readyBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "ready",
		SessionID: wt.tunnelID,
	})
	hsCtx, hsCancel := context.WithTimeout(wt.ctx, s.cfg.HandshakeTimeout)
	defer hsCancel()
	if err := wt.pcWS.Write(hsCtx, websocket.MessageText, readyBytes); err != nil {
		s.releaseWebTunnel(wt)
		return nil, errWebTunnelUnavailable
	}

	wt.pcWS.SetReadLimit(relayproto.MaxDataReadLimit)
	rawConn := relayproto.NewChunkedConn(
		websocket.NetConn(wt.ctx, wt.pcWS, websocket.MessageBinary),
		relayproto.DataWriteChunkSize,
	)

	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		Certificates:           []tls.Certificate{ws.GWIdentity.Cert},
		NextProtos:             []string{relayproto.ALPNWeb},
		InsecureSkipVerify:     true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, verr := relayproto.VerifyPeerSPKI(cs, relayproto.ALPNWeb, ws.PCFP)
			return verr
		},
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	_ = tlsConn.SetDeadline(time.Now().Add(s.cfg.HandshakeTimeout))
	if err := tlsConn.HandshakeContext(hsCtx); err != nil {
		s.releaseWebTunnel(wt)
		if isTLSAuthRejectError(err) {
			return nil, errWebTunnelRejected
		}
		return nil, errWebTunnelUnavailable
	}
	_ = tlsConn.SetDeadline(time.Time{})

	sniffConn := &tlsErrorSniffConn{Conn: tlsConn, wt: wt}
	bwConn := &bwLimitedWebConn{
		Conn:     sniffConn,
		ctx:      wt.ctx,
		srv:      s,
		ownerSub: ws.OwnerSub,
		poolTier: ws.OwnerTier,
	}
	yamuxSess, err := yamux.Client(bwConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		_ = tlsConn.Close()
		s.releaseWebTunnel(wt)
		if wt.rejectedByTLS.Load() || isTLSAuthRejectError(err) {
			return nil, errWebTunnelRejected
		}
		return nil, errWebTunnelUnavailable
	}
	wt.setTransport(tlsConn, yamuxSess)

	// 1-RTT yamux Ping verifies that the PC accepted our TLS 1.3 client certificate
	// (in TLS 1.3, server-side client-cert alerts arrive post-handshake on the first Read).
	pingDone := make(chan error, 1)
	go func() {
		_, perr := yamuxSess.Ping()
		pingDone <- perr
	}()
	select {
	case perr := <-pingDone:
		if perr != nil {
			s.releaseWebTunnel(wt)
			if wt.rejectedByTLS.Load() || isTLSAuthRejectError(perr) {
				return nil, errWebTunnelRejected
			}
			return nil, errWebTunnelUnavailable
		}
	case <-hsCtx.Done():
		s.releaseWebTunnel(wt)
		if wt.rejectedByTLS.Load() {
			return nil, errWebTunnelRejected
		}
		return nil, errWebTunnelUnavailable
	}

	wt.lastStreamClosedAt.Store(s.nowFn().UnixNano())
	go ws.watchTunnelIdle(wt)
	return wt, nil
}

func (ws *WebGatewaySession) watchTunnelIdle(wt *activeWebTunnel) {
	s := ws.srv
	idleTimeout := s.cfg.WebTunnelIdleTimeout
	interval := idleTimeout / 6
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()

	for {
		select {
		case <-wt.ctx.Done():
			return
		case <-tk.C:
			if !wt.isHealthy() {
				ws.detachTunnelIfCurrent(wt)
				s.releaseWebTunnel(wt)
				return
			}
			now := s.nowFn()
			if wt.minCertExp > 0 && now.Unix() >= wt.minCertExp {
				ws.detachTunnelIfCurrent(wt)
				s.releaseWebTunnel(wt)
				return
			}
			if wt.inFlightStreams.Load() == 0 {
				lastClosed := time.Unix(0, wt.lastStreamClosedAt.Load())
				if now.Sub(lastClosed) >= idleTimeout {
					// Idle timeout reached: close yamux.Session to free Relay slot,
					// while keeping WebGatewaySession alive for transparent lazy reconnect.
					ws.detachTunnelIfCurrent(wt)
					s.releaseWebTunnel(wt)
					return
				}
			}
		}
	}
}

func (ws *WebGatewaySession) detachTunnelIfCurrent(wt *activeWebTunnel) {
	ws.dialMu.Lock()
	if ws.tunnel == wt {
		ws.tunnel = nil
	}
	ws.dialMu.Unlock()
}

func hasPathSegmentPrefix(cleanPath, prefix string) bool {
	return cleanPath == prefix || strings.HasPrefix(cleanPath, prefix+"/")
}

// isWebProxyBlockedRoute implements the §4.4 edge 404 denylist (defense in depth alongside PC).
func isWebProxyBlockedRoute(r *http.Request) bool {
	raw := r.URL.Path
	rawEsc := r.URL.EscapedPath()
	lowerRaw := strings.ToLower(raw + " " + rawEsc)
	if strings.Contains(lowerRaw, "..") ||
		strings.Contains(lowerRaw, "\\") ||
		strings.Contains(lowerRaw, "%2e") ||
		strings.Contains(lowerRaw, "%2f") ||
		strings.Contains(lowerRaw, "%5c") {
		return true
	}

	p := strings.ToLower(path.Clean("/" + raw))
	// Hard-blocked prefixes regardless of HTTP method.
	blockedPrefixes := []string{
		"/_iflyterm",
		"/api/agy/hook",
		"/api/agy/internal",
		"/api/agy/auto-retry/config",
		"/api/fs/complete",
		"/api/local",
		"/api/voice/config",
		"/api/voice/habits",
		"/api/voice/profile",
		"/api/voice/rules",
		"/api/voice/agent-profiles",
		"/api/voice/memory/export",
		"/api/voice/memory/import",
		"/api/diag",
		"/api/astudio/launch",
		"/api/astudio/auth/bearer",
		"/api/astudio/select-device",
		"/api/astudio/logout",
		"/api/server/upgrade",
		"/api/sessions/open-terminal",
		"/api/fed/hosts/alias",
		"/api/fed/hosts/revoke",
		"/api/fed/lockdown",
		"/api/fed/send",
	}
	for _, pfx := range blockedPrefixes {
		if hasPathSegmentPrefix(p, pfx) {
			return true
		}
	}
	if strings.HasPrefix(p, "/api/voice/import-") {
		return true
	}
	// Pattern-matched privileged federation routes: /api/fed/turns/*/takeover & /api/fed/reqs/*/cancel
	if strings.HasPrefix(p, "/api/fed/turns/") && strings.HasSuffix(p, "/takeover") {
		return true
	}
	if strings.HasPrefix(p, "/api/fed/reqs/") && strings.HasSuffix(p, "/cancel") {
		return true
	}
	// Fail-closed: block ALL non-GET/HEAD write methods under /api/fed/* (incl. POST/DELETE /api/fed/exposures*).
	if hasPathSegmentPrefix(p, "/api/fed") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		return true
	}
	// Fail-closed: allow read-only GET/HEAD on /api/server/update-channel, block ALL writes over public WebGateway.
	if hasPathSegmentPrefix(p, "/api/server/update-channel") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		return true
	}
	return false
}

// isBackgroundPollRequest identifies automatic background polling requests that MUST NOT
// extend the session's application-layer idle timeout (lastUserActivityAt).
func isBackgroundPollRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	switch p {
	case "/api/sessions", "/api/agy/auth/pending", "/_web/api/session":
		return true
	case "/api/agy/conversations":
		return r.URL.Query().Get("tabs_only") == "1"
	default:
		return false
	}
}

func isWebSocketUpgradeRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, tok := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			return true
		}
	}
	return false
}

func isBrowserHTMLNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	if p == "/" || p == "/chat" || p == "/terminal" {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html") && !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/ws")
}

const (
	defaultMaxWebProxyBodyBytes = 4 << 20 // 4 MiB default body limit for non-upload proxy routes
	maxWebVoiceSTTBodyBytes     = 6 << 20 // 6 MiB body limit for /api/voice/stt audio uploads
)

// webProxyResponseHeaderTimeout bounds how long the relay waits for PC response headers
// before aborting a hung stream (prevents slow upstreams from exhausting the 32-stream cap),
// while leaving long-lived SSE bodies unaffected once headers arrive.
var webProxyResponseHeaderTimeout = 60 * time.Second

func (gw *WebGateway) handleProxy(w http.ResponseWriter, r *http.Request) {
	// 1. Edge 404 denylist FIRST (never leaks existence or touches PC tunnel).
	if isWebProxyBlockedRoute(r) {
		http.NotFound(w, r)
		return
	}

	now := gw.srv.nowFn()
	// 2. Session cookie authentication.
	ws, hasCookie, invalidated := gw.lookupActiveSession(r, now)
	if ws == nil {
		if !hasCookie && isBrowserHTMLNavigation(r) {
			http.Redirect(w, r, "/_web/login", http.StatusFound)
			return
		}
		if hasCookie && invalidated {
			clearWebAuthCookies(w)
		}
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "unauthorized"})
		return
	}

	// 3. WebSocket upgrade vs HTTP/SSE proxy.
	if isWebSocketUpgradeRequest(r) {
		gw.handleProxyWS(w, r, ws)
		return
	}

	// 3b. Lightweight per-session / per-IP QPS rate limit for HTTP/SSE proxy traffic.
	clientIP := gw.srv.extractClientIP(r)
	if !gw.srv.checkWebProxyRate(ws.WebSID, clientIP, false, now) {
		gw.srv.totalRateLimited.Add(1)
		w.Header().Set("Retry-After", "1")
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "rate_limited"})
		return
	}

	// 4. Write-method CSRF + Origin + Sec-Fetch-Site enforcement.
	isSafeMethod := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	if !isSafeMethod {
		if !gw.verifyBrowserSameOrigin(r, true, ws.WebSID) {
			writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "csrf_failed"})
			return
		}
	}

	// 5. Refresh application-layer user activity ONLY for non-background-poll requests.
	if !isBackgroundPollRequest(r) {
		ws.touchUserActivity(now)
	}

	// 6. Enforce request body cap before forwarding (16 MiB upload, 6 MiB voice STT, 4 MiB default).
	cleanPath := path.Clean("/" + r.URL.Path)
	bodyLimit := int64(defaultMaxWebProxyBodyBytes)
	bodyTooLargeCode := "body_too_large"
	switch cleanPath {
	case "/api/agy/upload":
		bodyLimit = maxWebUploadBodyBytes
		bodyTooLargeCode = "upload_too_large"
	case "/api/voice/stt":
		bodyLimit = maxWebVoiceSTTBodyBytes
		bodyTooLargeCode = "body_too_large"
	}
	if r.ContentLength > bodyLimit {
		writeWebJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": bodyTooLargeCode})
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	}

	// 7. Singleflight ensureTunnel BEFORE opening stream or consuming r.Body!
	wt, err := ws.ensureTunnel(r.Context())
	if err != nil {
		gw.writeTunnelError(w, ws, err)
		return
	}

	// 8. Stream-proxy HTTP/SSE/Upload/Download over a single tracked yamux stream.
	// Synchronize openedStream/dialErr across http.Transport's background dialConnFor goroutine
	// and request cancellation so inFlightStreams can never leak or race.
	var streamUsed atomic.Bool
	var stMu sync.Mutex
	var reqDone bool
	var openedStream *trackedWebStream
	var dialErr error
	transport := &http.Transport{
		DisableCompression:    true,
		DisableKeepAlives:     true,
		MaxIdleConns:          1,
		ResponseHeaderTimeout: webProxyResponseHeaderTimeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !streamUsed.CompareAndSwap(false, true) {
				return nil, errWebTunnelUnavailable
			}
			st, oerr := wt.openTrackedStream(gw.srv, false)
			if oerr != nil {
				stMu.Lock()
				dialErr = oerr
				stMu.Unlock()
				return nil, oerr
			}
			stMu.Lock()
			if reqDone {
				stMu.Unlock()
				_ = st.Close()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, errWebTunnelUnavailable
			}
			openedStream = st
			stMu.Unlock()
			return st, nil
		},
	}
	defer func() {
		stMu.Lock()
		reqDone = true
		st := openedStream
		openedStream = nil
		stMu.Unlock()
		if st != nil {
			_ = st.Close()
		}
	}()

	targetHost := gw.webCanonicalHost(r)
	lowerCleanPath := strings.ToLower(cleanPath)
	isAPIPath := lowerCleanPath == "/api" || strings.HasPrefix(lowerCleanPath, "/api/")

	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1, // Zero-buffering streaming for /api/agy/btw SSE and chunked responses
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{
				Scheme:   "http",
				Host:     targetHost,
				Path:     pr.In.URL.Path,
				RawPath:  pr.In.URL.RawPath,
				RawQuery: pr.In.URL.RawQuery,
			}
			pr.Out.Host = targetHost
			// Strip gateway cookies, CSRF header, and proxy forwarding headers before reaching PC.
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del(headerWebCSRF)
			pr.Out.Header.Del("X-Forwarded-For")
			pr.Out.Header.Del("X-Forwarded-Host")
			pr.Out.Header.Del("X-Forwarded-Proto")
			pr.Out.Header.Del("Forwarded")
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			if isAPIPath {
				resp.Header.Set("Cache-Control", "private, no-store")
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, perr error) {
			stMu.Lock()
			derr := dialErr
			stMu.Unlock()
			if derr != nil {
				gw.writeTunnelError(rw, ws, derr)
				return
			}
			if wt.rejectedByTLS.Load() || isTLSAuthRejectError(perr) {
				gw.writeTunnelError(rw, ws, errWebTunnelRejected)
				return
			}
			var maxBytesErr *http.MaxBytesError
			if errors.As(perr, &maxBytesErr) {
				writeWebJSON(rw, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": bodyTooLargeCode})
				return
			}
			writeWebJSON(rw, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "upstream_error"})
		},
	}

	proxy.ServeHTTP(w, r)
}

func (gw *WebGateway) writeTunnelError(w http.ResponseWriter, ws *WebGatewaySession, err error) {
	switch {
	case errors.Is(err, errWebTunnelRejected):
		gw.destroySession(ws.WebSID)
		clearWebAuthCookies(w)
		writeWebJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "session_rejected"})
	case errors.Is(err, errWebSessionStreamCap):
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "stream_limit_reached"})
	default:
		// 503 preserves browser cookies so transient PC offline never logs out the user.
		writeWebJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "pc_offline"})
	}
}

func (gw *WebGateway) handleProxyWS(w http.ResponseWriter, r *http.Request, ws *WebGatewaySession) {
	cleanPath := path.Clean("/" + r.URL.Path)
	if cleanPath != "/ws" && cleanPath != "/ws/agy/chat" {
		http.NotFound(w, r)
		return
	}
	// Separate WebSocket handshake rate limit (isolated from HTTP polling/static loads).
	clientIP := gw.srv.extractClientIP(r)
	if !gw.srv.checkWebProxyRate(ws.WebSID, clientIP, true, gw.srv.nowFn()) {
		gw.srv.totalRateLimited.Add(1)
		w.Header().Set("Retry-After", "1")
		writeWebJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "code": "rate_limited"})
		return
	}
	// Strict CSWSH defense: verify Origin == https://<WebPublicHost> + Sec-Fetch-Site == same-origin.
	if !gw.verifyBrowserSameOrigin(r, false, "") {
		writeWebJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "invalid_origin"})
		return
	}

	wt, err := ws.ensureTunnel(r.Context())
	if err != nil {
		gw.writeTunnelError(w, ws, err)
		return
	}

	upStream, err := wt.openTrackedStream(gw.srv, true)
	if err != nil {
		gw.writeTunnelError(w, ws, err)
		return
	}
	defer upStream.Close()

	// Build clean HTTP/1.1 Upgrade request to PC:
	// - Keep Host == WebPublicHost (matching Origin for PC's isSameOrigin check)
	// - Explicitly strip Sec-WebSocket-Extensions (PC's hand-written ws.go does not support permessage-deflate)
	// - Strip Cookie & X-IFlyTerm-CSRF
	targetHost := gw.webCanonicalHost(r)
	upReq := &http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Path:     r.URL.Path,
			RawPath:  r.URL.RawPath,
			RawQuery: r.URL.RawQuery,
		},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Host:       targetHost,
		Header:     make(http.Header),
	}
	for _, k := range []string{
		"Upgrade",
		"Connection",
		"Sec-WebSocket-Key",
		"Sec-WebSocket-Version",
		"Sec-WebSocket-Protocol",
		"Origin",
		"User-Agent",
	} {
		if vals := r.Header.Values(k); len(vals) > 0 {
			cp := make([]string, len(vals))
			copy(cp, vals)
			upReq.Header[k] = cp
		}
	}
	upReq.Header.Del("Sec-WebSocket-Extensions")
	upReq.Header.Del("Cookie")
	upReq.Header.Del(headerWebCSRF)

	_ = upStream.SetDeadline(time.Now().Add(10 * time.Second))
	if err := upReq.Write(upStream); err != nil {
		if wt.rejectedByTLS.Load() || isTLSAuthRejectError(err) {
			gw.writeTunnelError(w, ws, errWebTunnelRejected)
			return
		}
		gw.writeTunnelError(w, ws, errWebTunnelUnavailable)
		return
	}

	upBR := bufio.NewReader(upStream)
	upResp, err := http.ReadResponse(upBR, upReq)
	if err != nil {
		if wt.rejectedByTLS.Load() || isTLSAuthRejectError(err) {
			gw.writeTunnelError(w, ws, errWebTunnelRejected)
			return
		}
		gw.writeTunnelError(w, ws, errWebTunnelUnavailable)
		return
	}
	_ = upStream.SetDeadline(time.Time{})

	upResp.Header.Del("Set-Cookie")
	upResp.Header.Del("Sec-WebSocket-Extensions")

	if upResp.StatusCode != http.StatusSwitchingProtocols {
		defer upResp.Body.Close()
		for k, vals := range upResp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(upResp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(upResp.Body, 64*1024))
		return
	}

	rc := http.NewResponseController(w)
	clientConn, clientRW, err := rc.Hijack()
	if err != nil {
		writeWebJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "hijack_failed"})
		return
	}
	defer clientConn.Close()
	_ = clientConn.SetDeadline(time.Time{})

	// Write upstream 101 Switching Protocols response cleanly to browser.
	_, _ = clientRW.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	_ = upResp.Header.Write(clientRW)
	_, _ = clientRW.WriteString("\r\n")
	if err := clientRW.Flush(); err != nil {
		return
	}

	// Flush any buffered bytes already read from upstream after the HTTP 101 header.
	if buffered := upBR.Buffered(); buffered > 0 {
		if peek, perr := upBR.Peek(buffered); perr == nil && len(peek) > 0 {
			if _, werr := clientConn.Write(peek); werr != nil {
				return
			}
			_, _ = upBR.Discard(len(peek))
		}
	}

	// Bidirectional streaming copy reusing RelayServer.bufPool.
	// Client -> PC path sniffs RFC 6455 opcodes without buffering payload so Ping/Pong
	// control frames do NOT extend lastUserActivityAt.
	done := make(chan struct{})
	go func() {
		select {
		case <-wt.ctx.Done():
			_ = clientConn.Close()
			_ = upStream.Close()
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		bufPtr := gw.srv.bufPool.Get().(*[]byte)
		defer gw.srv.bufPool.Put(bufPtr)
		n, _ := io.CopyBuffer(clientConn, upBR, *bufPtr)
		if n > 0 {
			gw.srv.totalBytes.Add(n)
		}
		_ = clientConn.Close()
		_ = upStream.Close()
	}()
	go func() {
		defer wg.Done()
		bufPtr := gw.srv.bufPool.Get().(*[]byte)
		defer gw.srv.bufPool.Put(bufPtr)
		n := gw.copyWSClientToUpstream(upStream, clientRW.Reader, *bufPtr, ws)
		if n > 0 {
			gw.srv.totalBytes.Add(n)
		}
		_ = upStream.Close()
		_ = clientConn.Close()
	}()
	wg.Wait()
	close(done)
}

// wsFrameActivitySniffer parses RFC 6455 client-to-server frame headers on the fly
// (zero payload buffering) to distinguish user data frames (Text/Binary) from Ping/Pong/Close.
type wsFrameActivitySniffer struct {
	state      int // 0=b0, 1=b1, 2=extLen, 3=maskKey, 4=payload
	opcode     byte
	masked     bool
	extRemain  int
	payloadRem uint64
	maskRemain int
	onUserData func()
}

func (s *wsFrameActivitySniffer) feed(data []byte) {
	for i := 0; i < len(data); {
		switch s.state {
		case 0:
			s.opcode = data[i] & 0x0F
			s.state = 1
			i++
		case 1:
			b1 := data[i]
			s.masked = (b1 & 0x80) != 0
			len7 := uint64(b1 & 0x7F)
			i++
			switch {
			case len7 < 126:
				s.payloadRem = len7
				s.advanceAfterLen()
			case len7 == 126:
				s.payloadRem = 0
				s.extRemain = 2
				s.state = 2
			default:
				s.payloadRem = 0
				s.extRemain = 8
				s.state = 2
			}
		case 2:
			s.payloadRem = (s.payloadRem << 8) | uint64(data[i])
			s.extRemain--
			i++
			if s.extRemain == 0 {
				s.advanceAfterLen()
			}
		case 3:
			s.maskRemain--
			i++
			if s.maskRemain == 0 {
				s.finishHeader()
			}
		case 4:
			avail := uint64(len(data) - i)
			if avail >= s.payloadRem {
				i += int(s.payloadRem)
				s.payloadRem = 0
				s.state = 0
			} else {
				s.payloadRem -= avail
				i = len(data)
			}
		}
	}
}

func (s *wsFrameActivitySniffer) advanceAfterLen() {
	if s.masked {
		s.maskRemain = 4
		s.state = 3
	} else {
		s.finishHeader()
	}
}

func (s *wsFrameActivitySniffer) finishHeader() {
	// Only Text (0x1) and Binary (0x2) frames represent real user input;
	// Ping (0x9), Pong (0xA), Close (0x8), and continuation control do NOT reset idle timer.
	if (s.opcode == 0x1 || s.opcode == 0x2) && s.onUserData != nil {
		s.onUserData()
	}
	if s.payloadRem == 0 {
		s.state = 0
	} else {
		s.state = 4
	}
}

func (gw *WebGateway) copyWSClientToUpstream(dst io.Writer, src io.Reader, buf []byte, ws *WebGatewaySession) int64 {
	var total int64
	sniffer := wsFrameActivitySniffer{
		onUserData: func() {
			ws.touchUserActivity(gw.srv.nowFn())
		},
	}
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			sniffer.feed(buf[:n])
			nw, werr := dst.Write(buf[:n])
			total += int64(nw)
			if werr != nil {
				return total
			}
		}
		if rerr != nil {
			return total
		}
	}
}
