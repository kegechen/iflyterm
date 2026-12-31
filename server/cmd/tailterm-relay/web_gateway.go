package main

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"wt-mirror/internal/relayproto"
)

const (
	cookieWebLoginBind       = "__Host-ift_login_bind"
	cookieWebSID             = "__Host-ift_web_sid"
	cookieWebCSRF            = "__Host-ift_web_csrf"
	headerWebCSRF            = "X-IFlyTerm-CSRF"
	clearSiteDataHeaderValue = `"cache", "cookies", "storage"`

	maxWebMobileAPIBodyBytes = 16 * 1024
	maxWebUploadBodyBytes    = 16 << 20
	maxWebLoginInitPerMin    = 5
	maxWebLoginSSEPerIP      = 3
	maxWebSessionTTLSec      = 7 * 86400
	tempWebIdleTimeoutSec    = 30 * 60
	trustWebMaxIdleSec       = 2 * 3600
)

var (
	errWebTunnelUnavailable = errors.New("pc offline or tunnel temporarily unavailable")
	errWebTunnelRejected    = errors.New("web session rejected, expired, or revoked")
	errWebSessionStreamCap  = errors.New("web session concurrent stream limit reached")
)

type webPendingReady struct {
	pcWS   *websocket.Conn
	tunnel *activeWebTunnel
}

type activeWebTunnel struct {
	tunnelID           string
	webSessionID       string
	nodeID             string
	ownerSub           string
	poolTier           string
	pcKid              string
	pcJTI              string
	pcIAT              int64
	mobileKid          string
	mobileJTI          string
	mobileIAT          int64
	minCertExp         int64
	ctx                context.Context
	cancel             context.CancelFunc
	pcWS               *websocket.Conn
	mu                 sync.Mutex
	tlsConn            *tls.Conn
	yamuxSess          *yamux.Session
	inFlightStreams    atomic.Int32
	inFlightWS         atomic.Int32
	lastStreamClosedAt atomic.Int64
	rejectedByTLS      atomic.Bool
	cleanupOnce        sync.Once
}

func (wt *activeWebTunnel) setTransport(tlsConn *tls.Conn, sess *yamux.Session) {
	wt.mu.Lock()
	wt.tlsConn = tlsConn
	wt.yamuxSess = sess
	wt.mu.Unlock()
}

func (wt *activeWebTunnel) session() *yamux.Session {
	wt.mu.Lock()
	defer wt.mu.Unlock()
	return wt.yamuxSess
}

func (wt *activeWebTunnel) isHealthy() bool {
	if wt == nil || wt.ctx.Err() != nil {
		return false
	}
	sess := wt.session()
	return sess != nil && !sess.IsClosed()
}

func (wt *activeWebTunnel) closeTransport() {
	if wt == nil {
		return
	}
	if wt.cancel != nil {
		wt.cancel()
	}
	wt.mu.Lock()
	ys := wt.yamuxSess
	tc := wt.tlsConn
	wt.mu.Unlock()
	if ys != nil {
		_ = ys.Close()
	}
	if tc != nil {
		_ = tc.Close()
	}
	if wt.pcWS != nil {
		_ = wt.pcWS.CloseNow()
	}
}

func (s *RelayServer) releaseWebTunnel(wt *activeWebTunnel) {
	if wt == nil {
		return
	}
	wt.cleanupOnce.Do(func() {
		s.stateMu.Lock()
		if wm := s.activeWebTunnels[wt.nodeID]; wm != nil && wm[wt.tunnelID] == wt {
			delete(wm, wt.tunnelID)
			if len(wm) == 0 {
				delete(s.activeWebTunnels, wt.nodeID)
			}
		}
		s.decNodeActiveLocked(wt.nodeID)
		if s.totalActive > 0 {
			s.totalActive--
		}
		if s.webActive > 0 {
			s.webActive--
		}
		if wt.poolTier == relayproto.TierFree {
			if s.publicActive > 0 {
				s.publicActive--
			}
			if s.publicWebActive > 0 {
				s.publicWebActive--
			}
			s.decUserSessionLocked(wt.ownerSub)
			s.decUserWebTunnelLocked(wt.ownerSub)
		}
		s.stateMu.Unlock()
		wt.closeTransport()
	})
}

// WebGatewaySession represents an authenticated public browser session bound to a single target PC.
type WebGatewaySession struct {
	WebSID            string
	WebSessionID      string
	NodeID            string
	PCFP              string
	PCName            string
	OwnerSub          string
	OwnerTier         string
	PCKid             string
	PCJTI             string
	PCIAT             int64
	PCExp             int64
	MobileKid         string
	MobileJTI         string
	MobileIAT         int64
	MobileExp         int64
	GWIdentity        *relayproto.Identity
	CreatedAt         time.Time
	ExpiresAt         time.Time
	IdleTimeoutSec    int64
	SessionCookieOnly bool

	lastUserActivityAt atomic.Int64
	closed             atomic.Bool

	dialMu      sync.Mutex
	tunnel      *activeWebTunnel
	dialing     chan struct{}
	lastDialErr error

	srv *RelayServer
}

func (ws *WebGatewaySession) touchUserActivity(now time.Time) {
	ws.lastUserActivityAt.Store(now.UnixNano())
}

func (ws *WebGatewaySession) lastUserActivity() time.Time {
	return time.Unix(0, ws.lastUserActivityAt.Load())
}

func (ws *WebGatewaySession) isIdleExpired(now time.Time) bool {
	if ws.IdleTimeoutSec <= 0 {
		return false
	}
	return now.Sub(ws.lastUserActivity()) >= time.Duration(ws.IdleTimeoutSec)*time.Second
}

func (ws *WebGatewaySession) isExpired(now time.Time) bool {
	if ws.closed.Load() {
		return true
	}
	if !now.Before(ws.ExpiresAt) {
		return true
	}
	if ws.PCExp > 0 && now.Unix() >= ws.PCExp {
		return true
	}
	if ws.MobileExp > 0 && now.Unix() >= ws.MobileExp {
		return true
	}
	return ws.isIdleExpired(now)
}

func (ws *WebGatewaySession) hasLiveTunnel() bool {
	ws.dialMu.Lock()
	wt := ws.tunnel
	ws.dialMu.Unlock()
	return wt != nil && wt.isHealthy()
}

func (ws *WebGatewaySession) closeAll() {
	ws.closed.Store(true)
	ws.dialMu.Lock()
	wt := ws.tunnel
	ws.tunnel = nil
	ws.dialMu.Unlock()
	if wt != nil && ws.srv != nil {
		ws.srv.releaseWebTunnel(wt)
	}
}

// WebGateway serves the /_web/* QR login state machine and reverse-proxies authenticated
// browser HTTP/SSE/WebSocket traffic over in-process mTLS+yamux tunnels to target PCs.
type WebGateway struct {
	srv     *RelayServer
	csrfKey [32]byte

	loginMu       sync.Mutex
	pendingLogins map[string]*pendingLogin
	initIPWindows map[string][]time.Time
	sseIPConns    map[string]int

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newWebGateway(srv *RelayServer) *WebGateway {
	gw := &WebGateway{
		srv:           srv,
		pendingLogins: make(map[string]*pendingLogin),
		initIPWindows: make(map[string][]time.Time),
		sseIPConns:    make(map[string]int),
	}
	if _, err := rand.Read(gw.csrfKey[:]); err != nil {
		panic("csprng unavailable for web gateway csrf key: " + err.Error())
	}
	ctx, cancel := context.WithCancel(context.Background())
	gw.cancel = cancel
	gw.wg.Add(1)
	go gw.gcLoop(ctx)
	return gw
}

func (gw *WebGateway) Close() {
	if gw == nil {
		return
	}
	if gw.cancel != nil {
		gw.cancel()
	}
	gw.wg.Wait()

	gw.loginMu.Lock()
	for lid, pl := range gw.pendingLogins {
		pl.broadcastLocked(loginSSEEvent{Event: "expired", Code: "shutdown"})
		delete(gw.pendingLogins, lid)
	}
	gw.loginMu.Unlock()

	var allSess []*WebGatewaySession
	var allTunnels []*activeWebTunnel
	gw.srv.stateMu.Lock()
	for sid, ws := range gw.srv.webSessions {
		allSess = append(allSess, ws)
		delete(gw.srv.webSessions, sid)
	}
	gw.srv.webSessionsByID = make(map[string]*WebGatewaySession)
	for _, wm := range gw.srv.activeWebTunnels {
		for _, wt := range wm {
			allTunnels = append(allTunnels, wt)
		}
	}
	gw.srv.stateMu.Unlock()

	for _, wt := range allTunnels {
		gw.srv.releaseWebTunnel(wt)
	}
	for _, ws := range allSess {
		ws.closeAll()
	}
}

func (gw *WebGateway) gcLoop(ctx context.Context) {
	defer gw.wg.Done()
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			gw.runGCOnce()
		}
	}
}

func (gw *WebGateway) runGCOnce() {
	now := gw.srv.nowFn()
	gw.loginMu.Lock()
	gw.pruneExpiredLoginsLocked(now)
	for ip, times := range gw.initIPWindows {
		kept := times[:0]
		for _, t := range times {
			if now.Sub(t) < time.Minute {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(gw.initIPWindows, ip)
		} else {
			gw.initIPWindows[ip] = kept
		}
	}
	gw.loginMu.Unlock()

	var expired []*WebGatewaySession
	gw.srv.stateMu.Lock()
	for sid, ws := range gw.srv.webSessions {
		if ws.isExpired(now) {
			delete(gw.srv.webSessions, sid)
			if gw.srv.webSessionsByID[ws.WebSessionID] == ws {
				delete(gw.srv.webSessionsByID, ws.WebSessionID)
			}
			expired = append(expired, ws)
		}
	}
	gw.srv.stateMu.Unlock()
	for _, ws := range expired {
		ws.closeAll()
	}
}

func (gw *WebGateway) webCanonicalHost(r *http.Request) string {
	if h := strings.TrimSpace(gw.srv.cfg.WebPublicHost); h != "" {
		return relayproto.CanonicalHost(h)
	}
	return relayproto.CanonicalHost(r.Host)
}

func (gw *WebGateway) expectedWebOrigin(r *http.Request) string {
	return "https://" + gw.webCanonicalHost(r)
}

func (gw *WebGateway) computeCSRFToken(webSID string) string {
	mac := hmac.New(sha256.New, gw.csrfKey[:])
	mac.Write([]byte(webSID))
	return hex.EncodeToString(mac.Sum(nil))
}

func (gw *WebGateway) verifyCSRFToken(webSID, got string) bool {
	if webSID == "" || !relayproto.IsLowerHex(got, 64) {
		return false
	}
	wantHex := gw.computeCSRFToken(webSID)
	wantBytes, err1 := hex.DecodeString(wantHex)
	gotBytes, err2 := hex.DecodeString(got)
	if err1 != nil || err2 != nil {
		return false
	}
	return hmac.Equal(wantBytes, gotBytes)
}

func (gw *WebGateway) verifyBrowserSameOrigin(r *http.Request, requireCSRF bool, webSID string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	expectedOrigin := gw.expectedWebOrigin(r)
	if gw.srv.cfg.WebPublicHost != "" {
		if origin != expectedOrigin {
			return false
		}
	} else {
		// Local test mode without WebPublicHost still requires strict matching host.
		canonHost := relayproto.CanonicalHost(r.Host)
		if origin != "https://"+canonHost && origin != "http://"+canonHost {
			return false
		}
	}
	if strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "same-origin" {
		return false
	}
	if requireCSRF {
		gotCSRF := strings.TrimSpace(r.Header.Get(headerWebCSRF))
		if !gw.verifyCSRFToken(webSID, gotCSRF) {
			return false
		}
	}
	return true
}

func clearWebAuthCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebSID,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     cookieWebCSRF,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Clear-Site-Data", clearSiteDataHeaderValue)
}

func writeWebJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// ServeHTTP dispatches /_web/* gateway endpoints and proxies all allowed PC web routes.
func (gw *WebGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if gw.srv.cfg.WebPublicHost != "" {
		if relayproto.CanonicalHost(r.Host) != relayproto.CanonicalHost(gw.srv.cfg.WebPublicHost) {
			silent404(w)
			return
		}
	}

	p := r.URL.Path
	if strings.HasPrefix(p, "/_web/") || p == "/_web" {
		switch p {
		case "/_web/login":
			gw.handleLoginPage(w, r)
		case "/_web/api/login/init":
			gw.handleLoginInit(w, r)
		case "/_web/api/login/events":
			gw.handleLoginEvents(w, r)
		case "/_web/api/login/scan":
			gw.handleLoginScan(w, r)
		case "/_web/api/login/approve":
			gw.handleLoginApprove(w, r)
		case "/_web/api/login/reject":
			gw.handleLoginReject(w, r)
		case "/_web/api/login/exchange":
			gw.handleLoginExchange(w, r)
		case "/_web/api/session":
			gw.handleSessionInfo(w, r)
		case "/_web/api/logout":
			gw.handleLogout(w, r)
		case "/_web/api/sessions/revoke":
			gw.handleSessionsRevoke(w, r)
		default:
			http.NotFound(w, r)
		}
		return
	}

	gw.handleProxy(w, r)
}

func (gw *WebGateway) destroySession(webSID string) {
	if webSID == "" {
		return
	}
	gw.srv.stateMu.Lock()
	ws := gw.srv.webSessions[webSID]
	if ws != nil {
		delete(gw.srv.webSessions, webSID)
		if gw.srv.webSessionsByID[ws.WebSessionID] == ws {
			delete(gw.srv.webSessionsByID, ws.WebSessionID)
		}
	}
	gw.srv.stateMu.Unlock()
	if ws != nil {
		ws.closeAll()
	}
}

func (gw *WebGateway) lookupActiveSession(r *http.Request, now time.Time) (ws *WebGatewaySession, hasCookie bool, invalidated bool) {
	c, err := r.Cookie(cookieWebSID)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, false, false
	}
	sid := strings.TrimSpace(c.Value)
	if !relayproto.IsLowerHex(sid, 64) {
		return nil, true, true
	}

	var toClose *WebGatewaySession
	gw.srv.stateMu.Lock()
	cur := gw.srv.webSessions[sid]
	if cur == nil {
		gw.srv.stateMu.Unlock()
		return nil, true, true
	}
	revoked := gw.isSessionRevokedLocked(cur, now)
	if cur.isExpired(now) || revoked {
		delete(gw.srv.webSessions, sid)
		if gw.srv.webSessionsByID[cur.WebSessionID] == cur {
			delete(gw.srv.webSessionsByID, cur.WebSessionID)
		}
		toClose = cur
		gw.srv.stateMu.Unlock()
		toClose.closeAll()
		return nil, true, true
	}
	gw.srv.stateMu.Unlock()
	return cur, true, false
}

func (gw *WebGateway) isSessionRevokedLocked(ws *WebGatewaySession, now time.Time) bool {
	s := gw.srv
	if s.trust != nil {
		if ws.PCJTI != "" && (s.trust.IsKidRevoked(ws.PCKid) || s.trust.IsRevoked(ws.OwnerSub, ws.PCJTI, ws.PCIAT)) {
			return true
		}
		if ws.MobileJTI != "" && (s.trust.IsKidRevoked(ws.MobileKid) || s.trust.IsRevoked(ws.OwnerSub, ws.MobileJTI, ws.MobileIAT)) {
			return true
		}
		if (ws.PCJTI != "" || ws.MobileJTI != "") && s.trust.IsRevoked(ws.OwnerSub, "", 0) {
			return true
		}
		if ws.OwnerTier == relayproto.TierFree && s.trust.IsRevocationsHardExpired(now) {
			return true
		}
	}
	if ws.OwnerTier == relayproto.TierFree && !s.bindings.HasNode(ws.OwnerSub, ws.NodeID, now) {
		return true
	}
	return false
}

// authenticateMobileWebAPI verifies body-bound Mode 2 (AuthV1) or Mode 1 (iflyterm-web-hmac-v1)
// signatures for mobile -> Web gateway API calls.
func (gw *WebGateway) authenticateMobileWebAPI(r *http.Request, rawBody []byte, now time.Time) (authIdentity, bool) {
	s := gw.srv
	clientIP := s.extractClientIP(r)
	if !s.checkIPRate(clientIP, now) {
		s.totalRateLimited.Add(1)
		return authIdentity{}, false
	}

	if s.cfg.AllowAnonymous {
		return authIdentity{
			Sub:      "anon:web",
			Tier:     relayproto.TierVIP,
			Scope:    relayproto.ScopeFull,
			IsStatic: true,
		}, true
	}

	tsStr, okTs := singleHeader(r, relayproto.HeaderTs)
	nonce, okNonce := singleHeader(r, relayproto.HeaderNonce)
	sig, okSig := singleHeader(r, relayproto.HeaderSig)
	if !okTs || !okNonce || !okSig || len(tsStr) == 0 || len(tsStr) > 20 || !relayproto.IsLowerHex(nonce, 32) {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	ts, err := parseStrictInt64(tsStr)
	if err != nil {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	diff := now.Unix() - ts
	if diff < -60 || diff > 60 {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}

	canonHost := gw.webCanonicalHost(r)
	certVals := r.Header.Values(relayproto.HeaderCert)
	if len(certVals) == 0 {
		// Mode 1: Body-bound iflyterm-web-hmac-v1
		toks := s.getTokens()
		if len(toks) == 0 || !relayproto.IsLowerHex(sig, 64) {
			s.recordAuthFail(clientIP, now)
			return authIdentity{}, false
		}
		if !relayproto.VerifyWebHMACV1Sig(toks, sig, canonHost, r.Method, r.URL.Path, rawBody, ts, nonce) {
			s.recordAuthFail(clientIP, now)
			return authIdentity{}, false
		}
		if res := s.vipNonces.checkAndInsert(nonce, "", 0, now); res != nonceOK {
			if res == nonceReplay {
				s.recordAuthFail(clientIP, now)
			} else {
				s.totalRateLimited.Add(1)
			}
			return authIdentity{}, false
		}
		return authIdentity{
			Sub:      s.effectiveStaticVIPSub(),
			Tier:     relayproto.TierVIP,
			Scope:    relayproto.ScopeFull,
			IsStatic: true,
		}, true
	}

	// Mode 2: Body-bound AuthV1 Ed25519 Passport
	if len(certVals) != 1 || !relayproto.IsLowerHex(sig, 128) || !s.trust.HasIssuerKeys() {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	certHdr := strings.TrimSpace(certVals[0])
	pc, perr := relayproto.ParsePassportCertHeader(certHdr)
	if perr != nil {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	if pc.Payload.Scope != relayproto.ScopeFull {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	if err := relayproto.CheckCertTimeWindow(&pc.Payload, now); err != nil {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	trustEpoch := s.trust.Epoch()
	issuerPub, okKid := s.trust.GetIssuerKey(pc.Payload.Kid)
	if !okKid {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	if s.trust.IsRevoked(pc.Payload.Sub, pc.Payload.JTI, pc.Payload.IAT) {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}
	if pc.Payload.Tier == relayproto.TierFree && s.trust.IsRevocationsHardExpired(now) {
		s.totalRateLimited.Add(1)
		return authIdentity{}, false
	}
	if !s.checkMode2CPURate(now) {
		s.totalRateLimited.Add(1)
		return authIdentity{}, false
	}

	certHash := sha256.Sum256([]byte(certHdr))
	if _, cached := s.verifiedCerts.Get(certHash, trustEpoch); !cached {
		if !ed25519.Verify(issuerPub, relayproto.PassportIssuerSignMessage(pc.PayloadRaw), pc.IssuerSig) {
			s.recordAuthFail(clientIP, now)
			return authIdentity{}, false
		}
		if s.trust.Epoch() == trustEpoch {
			s.verifiedCerts.Put(certHash, trustEpoch, pc)
		}
	}

	if !relayproto.VerifyAuthV1Sig(pc.UserPub, sig, canonHost, r.Method, r.URL.Path, rawBody, ts, nonce) {
		s.recordAuthFail(clientIP, now)
		return authIdentity{}, false
	}

	if pc.Payload.Tier == relayproto.TierVIP {
		if res := s.vipNonces.checkAndInsert(nonce, "", 0, now); res != nonceOK {
			if res == nonceReplay {
				s.recordAuthFail(clientIP, now)
			} else {
				s.totalRateLimited.Add(1)
			}
			return authIdentity{}, false
		}
	} else {
		if !s.checkFreeSubRate(pc.Payload.Sub, false, now) {
			s.totalRateLimited.Add(1)
			return authIdentity{}, false
		}
		if res := s.freeNonces.checkAndInsert(nonce, pc.Payload.Sub, defaultFreeSubMaxNonces, now); res != nonceOK {
			if res == nonceReplay {
				s.recordAuthFail(clientIP, now)
			} else {
				s.totalRateLimited.Add(1)
			}
			return authIdentity{}, false
		}
	}

	return authIdentity{
		Sub:      pc.Payload.Sub,
		Tier:     pc.Payload.Tier,
		Scope:    pc.Payload.Scope,
		BindNode: pc.Payload.BindNode,
		MaxHosts: pc.Payload.MaxHosts,
		Kid:      pc.Payload.Kid,
		JTI:      pc.Payload.JTI,
		CertIAT:  pc.Payload.IAT,
		CertEXP:  pc.Payload.EXP,
	}, true
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	lr := http.MaxBytesReader(w, r.Body, limit)
	return io.ReadAll(lr)
}

func maskClientIP(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "unknown"
	}
	addr = addr.Unmap()
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.%d.*.*", b[0], b[1])
	}
	pfx := netip.PrefixFrom(addr, 48).Masked()
	return pfx.String()
}

func constantTimeEqualString(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
