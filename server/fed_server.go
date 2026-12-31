package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"wt-mirror/internal/relayproto"
)

const (
	fedUINonceHeader       = "X-IFlyTerm-UI-Nonce"
	fedUISessionCookieName = "iflyterm_ui_sid"
	fedUISessionMaxEntries = 128
	fedUISessionTTL        = 24 * time.Hour
	fedUIBootstrapTTL      = 60 * time.Second
	fedUIBootstrapMax      = 32
	fedMaxBusyQueueSize    = 4
)

// FedExposureSummary is the compact exposure status projected onto AgyTabSummary for UI badges.
type FedExposureSummary struct {
	GrantID           string   `json:"grant_id"`
	Active            bool     `json:"active"`
	Tier              string   `json:"tier"`
	UnsafeSoftCLI     bool     `json:"unsafe_soft_cli,omitempty"`
	ExpiresAtMs       int64    `json:"expires_at_ms"`
	AllowedRoots      []string `json:"allowed_roots,omitempty"`
	AllowedPrincipals []string `json:"allowed_principals,omitempty"`
	SessionLifetime   bool     `json:"session_lifetime"`
}

func fedExposureSummaryFromGrant(g *FedExposureGrant, now time.Time) *FedExposureSummary {
	if g == nil || !g.IsActive(now) {
		return nil
	}
	return &FedExposureSummary{
		GrantID:           g.GrantID,
		Active:            true,
		Tier:              g.Tier,
		UnsafeSoftCLI:     g.UnsafeSoftCLI,
		ExpiresAtMs:       g.ExpiresAtMs,
		AllowedRoots:      append([]string(nil), g.AllowedRoots...),
		AllowedPrincipals: append([]string(nil), g.AllowedPrincipals...),
		SessionLifetime:   g.SessionLifetime,
	}
}

// fedUINonceManager holds an ephemeral, memory-only 256-bit UI nonce and memory-only
// browser session table (`iflyterm_ui_sid` HttpOnly cookies) per daemon boot.
// Neither is ever persisted to disk, so same-UID processes reading web.json cannot forge
// privileged browser requests (P0-1, P0-2, R3).
type fedUINonceManager struct {
	mu               sync.RWMutex
	nonce            string
	webToken         string
	uiSessions       map[string]time.Time
	bootstrapTickets map[string]time.Time
}

func (m *fedUINonceManager) SetWebToken(tok string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.webToken = strings.TrimSpace(tok)
	m.mu.Unlock()
}

func (m *fedUINonceManager) WebToken() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	tok := m.webToken
	m.mu.RUnlock()
	return tok
}

func newFedUINonceManager() *fedUINonceManager {
	n, err := relayproto.RandomHex(32)
	if err != nil {
		n = randomHexToken(32)
	}
	return &fedUINonceManager{
		nonce:            n,
		uiSessions:       make(map[string]time.Time),
		bootstrapTickets: make(map[string]time.Time),
	}
}

// IssueBootstrapTicket mints a single-use, short-lived (60s) memory-only ticket that may be
// redeemed once on GET /chat?ui_ticket=<ticket> to establish a memory-only iflyterm_ui_sid
// browser session without relying on static web.json tokens or forgeable Sec-Fetch-Mode headers.
func (m *fedUINonceManager) IssueBootstrapTicket() string {
	if m == nil {
		return ""
	}
	ticket, err := relayproto.RandomHex(32)
	if err != nil {
		ticket = randomHexToken(32)
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bootstrapTickets == nil {
		m.bootstrapTickets = make(map[string]time.Time)
	}
	for k, ts := range m.bootstrapTickets {
		if now.Sub(ts) > fedUIBootstrapTTL {
			delete(m.bootstrapTickets, k)
		}
	}
	for len(m.bootstrapTickets) >= fedUIBootstrapMax {
		var oldestK string
		var oldestT time.Time
		for k, ts := range m.bootstrapTickets {
			if oldestK == "" || ts.Before(oldestT) {
				oldestK = k
				oldestT = ts
			}
		}
		if oldestK == "" {
			break
		}
		delete(m.bootstrapTickets, oldestK)
	}
	m.bootstrapTickets[ticket] = now
	return ticket
}

// RedeemBootstrapTicket atomically consumes a single-use bootstrap ticket if unexpired.
func (m *fedUINonceManager) RedeemBootstrapTicket(ticket string) bool {
	if m == nil {
		return false
	}
	ticket = strings.TrimSpace(ticket)
	if len(ticket) < 32 {
		return false
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	ts, ok := m.bootstrapTickets[ticket]
	if !ok {
		return false
	}
	delete(m.bootstrapTickets, ticket)
	return now.Sub(ts) <= fedUIBootstrapTTL
}

func (m *fedUINonceManager) Nonce() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.nonce
}

func (m *fedUINonceManager) Verify(got string) bool {
	if m == nil {
		return false
	}
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	m.mu.RLock()
	cur := m.nonce
	m.mu.RUnlock()
	return cur != "" && subtle.ConstantTimeCompare([]byte(got), []byte(cur)) == 1
}

// IssueBrowserSession mints a new 256-bit memory-only browser session ID (never written to disk).
func (m *fedUINonceManager) IssueBrowserSession() string {
	if m == nil {
		return ""
	}
	sid, err := relayproto.RandomHex(32)
	if err != nil {
		sid = randomHexToken(32)
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.uiSessions == nil {
		m.uiSessions = make(map[string]time.Time)
	}
	for k, ts := range m.uiSessions {
		if now.Sub(ts) > fedUISessionTTL {
			delete(m.uiSessions, k)
		}
	}
	for len(m.uiSessions) >= fedUISessionMaxEntries {
		var oldestK string
		var oldestT time.Time
		for k, ts := range m.uiSessions {
			if oldestK == "" || ts.Before(oldestT) {
				oldestK = k
				oldestT = ts
			}
		}
		if oldestK == "" {
			break
		}
		delete(m.uiSessions, oldestK)
	}
	m.uiSessions[sid] = now
	return sid
}

// VerifyBrowserSession validates a memory-only `iflyterm_ui_sid` cookie value.
func (m *fedUINonceManager) VerifyBrowserSession(sid string) bool {
	if m == nil {
		return false
	}
	sid = strings.TrimSpace(sid)
	if len(sid) < 32 {
		return false
	}
	now := time.Now()
	m.mu.RLock()
	ts, ok := m.uiSessions[sid]
	m.mu.RUnlock()
	return ok && now.Sub(ts) <= fedUISessionTTL
}

// IssueOrVerifyForBrowserHTML decides whether GET / or GET /chat may receive the in-memory UI nonce (P0-1):
//   - Refuses any request carrying Authorization (Bearer/etc.) or X-IFlyTerm-Client
//   - Refuses any relay/P2P/web-gateway tunnel request
//   - Returns the memory-only UI nonce for an already-established, verified `iflyterm_ui_sid` cookie
//   - Or redeems a single-use memory-only `?ui_ticket=<ticket>` (issued only via admin.json or
//     mobile mTLS POST /api/fed/ui-session/bootstrap) to mint `iflyterm_ui_sid` HttpOnly cookie
//   - NEVER self-mints `iflyterm_ui_sid` solely from forgeable `Sec-Fetch-Mode: navigate` + web.json token.
func (m *fedUINonceManager) IssueOrVerifyForBrowserHTML(w http.ResponseWriter, r *http.Request) string {
	_, nonce := m.RedeemOrVerifyForBrowserHTML(w, r)
	return nonce
}

// RedeemOrVerifyForBrowserHTML works like IssueOrVerifyForBrowserHTML and also reports
// whether a single-use `?ui_ticket=` was freshly redeemed on this request so browser HTML
// navigations can 302-strip `ui_ticket` from the address bar (preventing history/Referer leaks).
func (m *fedUINonceManager) RedeemOrVerifyForBrowserHTML(w http.ResponseWriter, r *http.Request) (redeemed bool, nonce string) {
	if m == nil || r == nil {
		return false, ""
	}
	// Never serve local browser memory session or UI nonce over any relay/P2P/web-gateway tunnel.
	if _, isRelay := RelayAuthFromContext(r.Context()); isRelay {
		return false, ""
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" ||
		strings.TrimSpace(r.Header.Get(peerClientHeaderKey)) != "" {
		return false, ""
	}
	if c, err := r.Cookie(fedUISessionCookieName); err == nil && m.VerifyBrowserSession(c.Value) {
		return false, m.Nonce()
	}
	if r.URL != nil {
		if ticket := strings.TrimSpace(r.URL.Query().Get("ui_ticket")); ticket != "" && m.RedeemBootstrapTicket(ticket) {
			if sid := m.IssueBrowserSession(); sid != "" {
				isSecure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
				http.SetCookie(w, &http.Cookie{
					Name:     fedUISessionCookieName,
					Value:    sid,
					Path:     "/",
					HttpOnly: true,
					Secure:   isSecure,
					SameSite: http.SameSiteStrictMode,
				})
				return true, m.Nonce()
			}
		}
	}
	return false, ""
}

func isAgentClientRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(r.Header.Get(peerClientHeaderKey)))
	return v == peerClientHeaderVal || v == "peer-cli" || v == "mcp"
}

// hasValidBrowserAuthCookie reports whether r carries a valid desktop browser session auth cookie
// (wt_mirror_token as set by web.go, or wt_auth).
// Strictly Fail-Closed (P0-4): returns false whenever uiNonces or expected webToken is empty
// (NEVER accepts an arbitrary non-empty cookie when expected == "").
// Note: this helper is ONLY for non-privileged UX classification when NO active security lock
// exists; it MUST NOT be used by isVerifiedHumanBrowserOrMobile for lock bypass or lock clearing.
func hasValidBrowserAuthCookie(r *http.Request, uiNonces *fedUINonceManager) bool {
	if r == nil || uiNonces == nil {
		return false
	}
	expected := strings.TrimSpace(uiNonces.WebToken())
	if expected == "" {
		return false
	}
	for _, name := range []string{"wt_mirror_token", "wt_auth"} {
		c, err := r.Cookie(name)
		if err != nil {
			continue
		}
		val := strings.TrimSpace(c.Value)
		if val == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(val), []byte(expected)) == 1 {
			return true
		}
	}
	return false
}

// isVerifiedHumanBrowserOrMobile reports whether r originates from a cryptographically or
// memory-verified human caller that CANNOT be forged by a local process holding only web.json:
//   - Verified paired mobile mTLS (RelayTransportMobileRelay / RelayTransportMobileP2P)
//   - Verified public temporary WebGateway session (RelayTransportWeb)
//   - PID-bound loopback X-IFlyTerm-Admin-Token CLI
//   - Memory-only HttpOnly `iflyterm_ui_sid` cookie minted via bootstrap ui_ticket (without Authorization or X-IFlyTerm-Client)
//
// Strictly Fail-Closed (P0-4): NEVER falls back to static web.json cookies (wt_mirror_token / wt_auth),
// Authorization Bearer, X-IFlyTerm-Client, or anonymous cookieless loopback requests.
func isVerifiedHumanBrowserOrMobile(r *http.Request, uiNonces *fedUINonceManager) bool {
	if r == nil {
		return false
	}
	if ra, ok := RelayAuthFromContext(r.Context()); ok {
		return ra.IsMobileMTLS() || ra.IsWebGateway()
	}
	if verifyLoopbackAdminHeader(r) {
		return true
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" ||
		strings.TrimSpace(r.Header.Get(peerClientHeaderKey)) != "" {
		return false
	}
	if uiNonces != nil {
		if c, err := r.Cookie(fedUISessionCookieName); err == nil && uiNonces.VerifyBrowserSession(c.Value) {
			return true
		}
	}
	return false
}

// hasAnyActiveVoiceReadOnlyTurn reports whether ANY active (non-expired, live-PID)
// voice-turn-state guard file currently exists on this host.
func hasAnyActiveVoiceReadOnlyTurn() bool {
	dir := voiceTurnStateDirFor(stateRootDir())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, voiceTurnStateFilePrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		pidStr := strings.TrimSuffix(strings.TrimPrefix(name, voiceTurnStateFilePrefix), ".json")
		n, perr := strconv.ParseUint(pidStr, 10, 32)
		if perr != nil || n == 0 {
			continue
		}
		if st, _ := ReadVoiceReadOnlyTurn(uint32(n)); st != nil {
			return true
		}
	}
	return false
}

// verifyLoopbackAdminHeader validates an independent admin.json CLI bearer token passed via
// X-IFlyTerm-Admin-Token on a direct loopback request (no Origin, no relay, no agent client header,
// and bound strictly to the current live daemon PID).
func verifyLoopbackAdminHeader(r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, isRelay := RelayAuthFromContext(r.Context()); isRelay {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" ||
		strings.TrimSpace(r.Header.Get(peerClientHeaderKey)) != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	got := strings.TrimSpace(r.Header.Get("X-IFlyTerm-Admin-Token"))
	if len(got) < 16 {
		return false
	}
	raw, err := os.ReadFile(relayAdminInfoPath())
	if err != nil {
		return false
	}
	var info adminInfoFile
	if json.Unmarshal(raw, &info) != nil || len(strings.TrimSpace(info.Token)) < 16 {
		return false
	}
	if info.PID == 0 || info.PID != uint32(os.Getpid()) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(strings.TrimSpace(info.Token))) == 1
}

// enforceMissingFedSourceIdentity implements P0-3 Fail-Closed defense:
// when any active_fed_turn or voice-readonly-turn guard exists on this host, any non-human
// loopback Bearer / CLI / MCP / script caller MUST provide source_wt_pid or source_conversation_id;
// omitting both (including by omitting X-IFlyTerm-Client) is rejected with 403.
func enforceMissingFedSourceIdentity(r *http.Request, srcWTPID uint32, srcSession string) error {
	return enforceMissingFedSourceIdentityWithUI(r, nil, srcWTPID, srcSession)
}

// readActiveNonExpiredFedTurn loads wt_pid_<wtPID>.json and treats expired guard files
// (ExpiresAtMs > 0 && now > ExpiresAtMs) as inactive so stale/expired controlled_task files
// can NEVER be borrowed by a confined read_only agent to bypass P0-5 causal guards.
func readActiveNonExpiredFedTurn(wtPID uint32) (*FedActiveTurnState, error) {
	st, err := ReadActiveFedTurn(wtPID)
	if err != nil || st == nil {
		return nil, err
	}
	if st.ExpiresAtMs > 0 && time.Now().UnixMilli() > st.ExpiresAtMs {
		return nil, nil
	}
	return st, nil
}

// hasActiveNonExpiredFedTurn reports whether at least one non-expired active_fed_turn
// guard file currently exists under fed-turn-state/ (prevents expired/corrupt leftovers
// from causing permanent non-human 403 DoS while keeping Fail-Closed defense active).
func hasActiveNonExpiredFedTurn() bool {
	entries, err := os.ReadDir(fedTurnStateDir())
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, fedTurnStateFilePrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		pidStr := strings.TrimSuffix(strings.TrimPrefix(name, fedTurnStateFilePrefix), ".json")
		n, perr := strconv.ParseUint(pidStr, 10, 32)
		if perr != nil || n == 0 {
			continue
		}
		if st, _ := readActiveNonExpiredFedTurn(uint32(n)); st != nil {
			return true
		}
	}
	return false
}

func enforceMissingFedSourceIdentityWithUI(r *http.Request, uiNonces *fedUINonceManager, srcWTPID uint32, srcSession string) error {
	if isVerifiedHumanBrowserOrMobile(r, uiNonces) {
		return nil
	}
	hasActiveFed := hasActiveNonExpiredFedTurn()
	hasActiveVoice := hasAnyActiveVoiceReadOnlyTurn()
	if !hasActiveFed && !hasActiveVoice {
		return nil
	}
	if srcWTPID == 0 && strings.TrimSpace(srcSession) == "" {
		return &FedProtoError{
			HTTPStatus: http.StatusForbidden,
			Code:       "fed_causal_identity_missing",
			Message:    "当前主机存在活跃受控/只读轮次，非人类调用禁止匿名省略 source_wt_pid / source_conversation_id",
		}
	}
	// P0-5 Fail-Closed: while any non-expired active_fed_turn exists on this host, a self-reported
	// source_wt_pid or source_conversation_id from an unprivileged non-human loopback caller is
	// untrusted. Reject missing, non-existent, expired, or unlocked PIDs so a confined read_only /
	// controlled_task agent cannot spoof another PID (or borrow an expired lock) to bypass guards.
	if hasActiveFed {
		if srcWTPID == 0 {
			return &FedProtoError{
				HTTPStatus: http.StatusForbidden,
				Code:       "fed_causal_source_unverified",
				Message:    "当前主机存在活跃跨机受控轮次，禁止非人类调用仅凭 source_conversation_id 绕过源 PID 因果校验",
			}
		}
		if st, err := readActiveNonExpiredFedTurn(srcWTPID); err != nil || st == nil {
			return &FedProtoError{
				HTTPStatus: http.StatusForbidden,
				Code:       "fed_causal_source_unverified",
				Message:    "当前主机存在活跃跨机受控轮次，拒绝自报无锁、过期或不存在的 source_wt_pid 绕过因果守卫",
			}
		}
	}
	return nil
}

// requireFedPrivilegedAuth enforces P0-1, P0-2 & UI R3 on sensitive federation configuration routes (★):
//   - Allows verified mobile mTLS tunnel (RelayAuthFromContext && authorized mobile device)
//   - Rejects ordinary loopback Bearer token / CLI / MCP callers (403 forbidden_loopback_token)
//   - Requires browser session: same-origin Origin + memory-only HttpOnly `iflyterm_ui_sid` cookie
//     (+ `wt_mirror_token` cookie when auth enabled) + memory-only X-IFlyTerm-UI-Nonce
//   - Returns explicit 403 `ui_nonce_expired` when nonce is missing/stale after daemon restart (R3)
func requireFedPrivilegedAuth(
	w http.ResponseWriter,
	r *http.Request,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	relayMgr *RelayManager,
	uiNonces *fedUINonceManager,
	webToken string,
	noAuth bool,
) bool {
	// Channel 1b: Independent PID-bound admin.json CLI control plane auth on direct loopback
	// (strictly verifies loopback IP, no relay, no Origin/proxy/agent headers, and live daemon PID).
	if verifyLoopbackAdminHeader(r) {
		return true
	}
	if !checkAuth(w, r) {
		return false
	}
	// Channel 1: Verified mobile mTLS tunnel (strictly IsMobileMTLS; NEVER allow WebGateway or fall through).
	if ra, ok := RelayAuthFromContext(r.Context()); ok {
		if ra.IsWebGateway() {
			writeFedJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"code":    FedErrUnauthorized,
				"message": "公网网页会话禁止访问跨主机联邦提权接口",
			})
			return false
		}
		if ra.IsMobileMTLS() && relayMgr != nil && relayMgr.IsDeviceAuthorized(ra.MobileDeviceFP) {
			return true
		}
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrUnauthorized,
			"message": "手机设备未授权或已被吊销",
		})
		return false
	}

	// Channel 2: Reject ordinary loopback Bearer token / CLI / MCP headers on privileged write routes (P0-1, P0-2).
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" ||
		strings.TrimSpace(r.Header.Get(peerClientHeaderKey)) != "" {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrForbiddenLoopbackToken,
			"message": "提权配置接口禁止使用普通 loopback Bearer Token，请通过浏览器会话、手机 App 或本机 CLI 管理面操作",
		})
		return false
	}

	// Require strict same-origin browser context.
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if origin != "" {
		if !isSameOrigin(r) {
			writeFedJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"code":    FedErrUnauthorized,
				"message": "禁止跨源调用提权接口",
			})
			return false
		}
	} else if fetchSite != "same-origin" {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrForbiddenLoopbackToken,
			"message": "缺少浏览器同源上下文，请从 Web 工作台或本机管理面操作",
		})
		return false
	}

	// P0-1: Require memory-only HttpOnly `iflyterm_ui_sid` cookie (never written to web.json).
	uiSidCookie, sidErr := r.Cookie(fedUISessionCookieName)
	if sidErr != nil || uiNonces == nil || !uiNonces.VerifyBrowserSession(uiSidCookie.Value) {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrForbiddenLoopbackToken,
			"message": "缺少有效浏览器内存会话凭证，请通过 Web 工作台页面操作",
		})
		return false
	}

	// When auth is enabled, also require HttpOnly `wt_mirror_token` cookie (already ruled out Bearer above).
	if !noAuth && webToken != "" {
		c, err := r.Cookie("wt_mirror_token")
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(webToken)) != 1 {
			writeFedJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"code":    FedErrForbiddenLoopbackToken,
				"message": "缺少有效浏览器 HttpOnly 会话 Cookie",
			})
			return false
		}
	}

	// Require memory-only X-IFlyTerm-UI-Nonce; return explicit ui_nonce_expired on mismatch/missing (R3).
	gotNonce := strings.TrimSpace(r.Header.Get(fedUINonceHeader))
	if !uiNonces.Verify(gotNonce) {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrUINonceExpired,
			"message": "页面安全会话已刷新，请重新载入页面以继续操作",
		})
		return false
	}
	return true
}

// --- ExistingTabExecutor: Phase 1 Session Delivery, Busy Guard, Watchdog & Stop-Hook Fallback ---

type queuedFedDelivery struct {
	principal      FedPrincipal
	grant          FedExposureGrant
	env            FedEnvelope
	wrappedPayload SanitizedPayload
}

// ExistingTabExecutor delivers cross-host tasks into explicitly exposed local Agent tabs,
// writes wt_pid_<N>.json guard state BEFORE PTY delivery, enforces busy 409/queueing,
// and implements Security Reviewer Note #1 (Stop-hook fallback reply extraction & push-back).
type ExistingTabExecutor struct {
	agyMgr         *agyManager
	fedMgr         *FedManager
	getCachedTitle func(uint32) string

	// Optional test hooks (nil in production).
	listTabsFn     func() []AgyTabSummary
	deliverFn      func(ctx context.Context, targetCID string, targetPID uint32, text string) error
	interruptFn    func(wtPID uint32) error
	extractReplyFn func(convID string) string

	mu            sync.Mutex
	busyQueues    map[uint32][]queuedFedDelivery
	activeByReqID map[string]uint32 // reqID -> wtPID
	timersByWT    map[uint32]*time.Timer
	nowFn         func() time.Time
}

func NewExistingTabExecutor(agyMgr *agyManager, fedMgr *FedManager, getCachedTitle func(uint32) string) *ExistingTabExecutor {
	return &ExistingTabExecutor{
		agyMgr:         agyMgr,
		fedMgr:         fedMgr,
		getCachedTitle: getCachedTitle,
		busyQueues:     make(map[uint32][]queuedFedDelivery),
		activeByReqID:  make(map[string]uint32),
		timersByWT:     make(map[uint32]*time.Timer),
		nowFn:          time.Now,
	}
}

func (e *ExistingTabExecutor) now() time.Time {
	if e != nil && e.nowFn != nil {
		return e.nowFn()
	}
	return time.Now()
}

func (e *ExistingTabExecutor) listLiveTabs() []AgyTabSummary {
	if e.listTabsFn != nil {
		return e.listTabsFn()
	}
	if e.agyMgr == nil {
		return nil
	}
	tabs := e.agyMgr.listLiveTabsOnly(e.getCachedTitle)
	for i := range tabs {
		if e.agyMgr.aliases != nil {
			tabs[i].Alias = e.agyMgr.aliases.Get(tabs[i].ConversationID, tabs[i].WTPID)
		}
		if e.agyMgr.roles != nil {
			tabs[i].Role = e.agyMgr.roles.GetSummary(tabs[i].ConversationID, tabs[i].WTPID)
		}
	}
	return tabs
}

func canonicalSessionKeyForTab(t AgyTabSummary) string {
	if isValidConvID(t.ConversationID) {
		return "conv:" + strings.TrimSpace(t.ConversationID)
	}
	if t.WTPID > 0 {
		return fmt.Sprintf("pid:%d", t.WTPID)
	}
	return ""
}

// ResolveCanonicalSessionKey normalizes alias:<name>, short:<4hex>, pid:<n>, conv:<cid>,
// or bare @alias/#4hex into a canonical `conv:<cid>` (or `pid:<n>` for blank tabs) BEFORE
// VisitedChain loop checks and ExposureGrant lookups.
func (e *ExistingTabExecutor) ResolveCanonicalSessionKey(rawRef string) string {
	ref := strings.TrimSpace(rawRef)
	if ref == "" {
		return ""
	}
	tabs := e.listLiveTabs()
	if len(tabs) == 0 {
		return ref
	}

	sel := ref
	switch {
	case strings.HasPrefix(strings.ToLower(ref), "conv:"):
		cid := strings.TrimSpace(ref[len("conv:"):])
		for _, t := range tabs {
			if strings.EqualFold(strings.TrimSpace(t.ConversationID), cid) {
				return canonicalSessionKeyForTab(t)
			}
		}
		return "conv:" + cid
	case strings.HasPrefix(strings.ToLower(ref), "pid:"):
		pidStr := strings.TrimSpace(ref[len("pid:"):])
		if v, err := strconv.ParseUint(pidStr, 10, 32); err == nil && v > 0 {
			for _, t := range tabs {
				if t.WTPID == uint32(v) {
					return canonicalSessionKeyForTab(t)
				}
			}
		}
		return ref
	case strings.HasPrefix(strings.ToLower(ref), "alias:"):
		sel = "@" + strings.TrimSpace(ref[len("alias:"):])
	case strings.HasPrefix(strings.ToLower(ref), "short:"):
		sel = "#" + strings.TrimSpace(ref[len("short:"):])
	}

	if tab, _, err := matchPeerTarget(tabs, sel); err == nil && tab != nil {
		if ck := canonicalSessionKeyForTab(*tab); ck != "" {
			return ck
		}
	}
	return ref
}

func (e *ExistingTabExecutor) findTabForSessionKey(sessionKey string) (*AgyTabSummary, bool) {
	tabs := e.listLiveTabs()
	key := strings.TrimSpace(sessionKey)
	for i := range tabs {
		t := tabs[i]
		if canonicalSessionKeyForTab(t) == key {
			cp := t
			return &cp, true
		}
		if strings.HasPrefix(key, "pid:") && fmt.Sprintf("pid:%d", t.WTPID) == key {
			cp := t
			return &cp, true
		}
		if strings.HasPrefix(key, "conv:") && strings.EqualFold("conv:"+strings.TrimSpace(t.ConversationID), key) {
			cp := t
			return &cp, true
		}
	}
	return nil, false
}

func (e *ExistingTabExecutor) sendPrompt(ctx context.Context, targetCID string, targetPID uint32, text string) error {
	if e.deliverFn != nil {
		return e.deliverFn(ctx, targetCID, targetPID, text)
	}
	if e.agyMgr == nil {
		return errors.New("agy manager unavailable")
	}
	_, err := e.agyMgr.dispatchDirectPrompt(ctx, targetCID, targetPID, text, "", "", nil, e.getCachedTitle)
	return err
}

func (e *ExistingTabExecutor) interruptTab(wtPID uint32) error {
	if e.interruptFn != nil {
		return e.interruptFn(wtPID)
	}
	return sendAgyControl(wtPID, "ctrl_c")
}

func (e *ExistingTabExecutor) extractLastAssistantReply(convID string) string {
	if e.extractReplyFn != nil {
		return e.extractReplyFn(convID)
	}
	if e.agyMgr == nil || !isValidConvID(convID) {
		return ""
	}
	parsed, err := e.agyMgr.getParsedTranscript(convID)
	if err != nil {
		return ""
	}
	for i := len(parsed.items) - 1; i >= 0; i-- {
		it := parsed.items[i]
		if it.Role == "assistant" && strings.TrimSpace(it.Content) != "" {
			return strings.TrimSpace(it.Content)
		}
	}
	return ""
}

// Deliver checks target busy state, writes wt_pid_<N>.json guard BEFORE PTY write,
// delivers the prompt-injection-wrapped payload, and arms the MaxExecSec timeout watchdog.
func (e *ExistingTabExecutor) Deliver(
	ctx context.Context,
	principal FedPrincipal,
	grant *FedExposureGrant,
	env FedEnvelope,
	wrappedPayload SanitizedPayload,
	queueIfBusy bool,
) (FedDeliverResult, error) {
	if grant == nil {
		return FedDeliverResult{ErrCode: FedErrExposureClosed, Message: "缺少有效暴露策略"}, &FedProtoError{HTTPStatus: 403, Code: FedErrExposureClosed, Message: "目标会话未开启跨机暴露"}
	}
	tab, ok := e.findTabForSessionKey(grant.SessionKey)
	if !ok || tab == nil || tab.WTPID == 0 {
		return FedDeliverResult{ErrCode: FedErrNotFound, Message: "目标会话当前未运行"}, &FedProtoError{HTTPStatus: 404, Code: FedErrNotFound, Message: "目标会话当前未运行"}
	}

	e.mu.Lock()
	existingTurn, _ := ReadActiveFedTurn(tab.WTPID)
	isBusy := existingTurn != nil || (tab.RunState != "" && tab.RunState != stateIdle)
	if isBusy {
		if !queueIfBusy {
			e.mu.Unlock()
			rs := tab.RunState
			if rs == "" || rs == stateIdle {
				rs = "fed_turn_active"
			}
			return FedDeliverResult{Busy: true, RunState: rs}, nil
		}
		q := e.busyQueues[tab.WTPID]
		if len(q) >= fedMaxBusyQueueSize {
			e.mu.Unlock()
			return FedDeliverResult{Busy: true, RunState: "queue_full"}, nil
		}
		gcp := *grant
		e.busyQueues[tab.WTPID] = append(q, queuedFedDelivery{
			principal:      principal,
			grant:          gcp,
			env:            env,
			wrappedPayload: wrappedPayload,
		})
		e.mu.Unlock()
		return FedDeliverResult{Accepted: true, Busy: true, Queued: true}, nil
	}

	// Atomically claim active_fed_turn on disk BEFORE delivering to PTY (zero TOCTOU).
	now := e.now()
	execSec := grant.MaxExecSec
	if execSec <= 0 {
		execSec = fedDefaultMaxExecSec
	}
	effectiveTier := env.RequestedTier
	if effectiveTier == "" {
		effectiveTier = grant.Tier
	}
	turn := FedActiveTurnState{
		WTPID:          tab.WTPID,
		ReqID:          env.ReqID,
		PrincipalID:    principal.PrincipalID,
		FromHostHandle: principal.Handle,
		FromSession:    env.FromSession,
		Tier:           effectiveTier,
		AllowedRoots:   append([]string(nil), grant.AllowedRoots...),
		TraceID:        env.TraceID,
		HopCount:       env.HopCount,
		MaxHops:        env.MaxHops,
		VisitedChain:   append([]string(nil), env.VisitedChain...),
		StartedAtMs:    now.UnixMilli(),
		ExpiresAtMs:    now.Add(time.Duration(execSec) * time.Second).UnixMilli(),
	}
	if err := WriteActiveFedTurn(turn); err != nil {
		e.mu.Unlock()
		return FedDeliverResult{}, err
	}
	e.activeByReqID[env.ReqID] = tab.WTPID
	e.armExecWatchdogLocked(tab.WTPID, env.ReqID, time.Duration(execSec)*time.Second)
	e.mu.Unlock()

	fpShort := principal.PeerFP
	if len(fpShort) > 8 {
		fpShort = fpShort[:8]
	}
	wrappedText := WrapUntrustedFedPayload(env, fpShort, wrappedPayload)
	if err := e.sendPrompt(ctx, tab.ConversationID, tab.WTPID, wrappedText); err != nil {
		// Roll back active turn guard if PTY write itself failed.
		e.mu.Lock()
		e.stopWatchdogLocked(tab.WTPID)
		delete(e.activeByReqID, env.ReqID)
		e.mu.Unlock()
		_ = ClearActiveFedTurn(tab.WTPID)
		return FedDeliverResult{}, err
	}
	if e.agyMgr != nil {
		e.agyMgr.notify()
	}
	return FedDeliverResult{Accepted: true}, nil
}

func (e *ExistingTabExecutor) armExecWatchdogLocked(wtPID uint32, reqID string, dur time.Duration) {
	e.stopWatchdogLocked(wtPID)
	e.timersByWT[wtPID] = time.AfterFunc(dur, func() {
		st, _ := ReadActiveFedTurn(wtPID)
		if st == nil || !strings.EqualFold(st.ReqID, reqID) {
			return
		}
		_ = e.interruptTab(wtPID)
		if e.fedMgr != nil {
			_, _ = e.fedMgr.ReqStore().TransitionState(reqID, "", FedReqStateTimedOut, "exec_timeout", "")
		}
		e.clearTurnAndDrain(wtPID, reqID)
	})
}

func (e *ExistingTabExecutor) stopWatchdogLocked(wtPID uint32) {
	if t, ok := e.timersByWT[wtPID]; ok && t != nil {
		t.Stop()
		delete(e.timersByWT, wtPID)
	}
}

// OnSessionStopHook is invoked by agyManager when a real CLI Stop hook confirms idle (P0-5 & Note #1).
// 1. If the active_fed_turn request has not yet reached terminal state (e.g. read_only without MCP),
//    extracts the final assistant reply, runs EgressPrivacyGateway, persists sanitized result_body,
//    and pushes DONE back to the initiator host!
// 2. Clears wt_pid_<N>.json guard file and drains the next queued cross-host task if any.
func (e *ExistingTabExecutor) OnSessionStopHook(wtPID uint32, convID string) {
	if e == nil || wtPID == 0 {
		return
	}
	turn, _ := ReadActiveFedTurn(wtPID)
	if turn == nil {
		return
	}

	if e.fedMgr != nil {
		rec, _ := e.fedMgr.ReqStore().GetForPrincipal(turn.ReqID, "")
		if rec != nil && !isFedReqTerminal(rec.State) {
			reply := e.extractLastAssistantReply(convID)
			if strings.TrimSpace(reply) == "" {
				reply = "(目标会话已停止响应，未产生文本输出)"
			}
			doneRec, sanitized, err := e.fedMgr.ReqStore().CompleteFromStopHook(turn.ReqID, e.fedMgr.Privacy(), reply, turn.AllowedRoots)
			if err == nil && doneRec != nil && sanitized != nil {
				// Asynchronously push sanitized DONE conclusion back to initiator host.
				if strings.HasPrefix(turn.PrincipalID, "host:") {
					targetFP := strings.TrimPrefix(turn.PrincipalID, "host:")
					if peerHost := e.fedMgr.Store().GetAuthorizedHost(targetFP); peerHost != nil {
						pushEnv := FedEnvelope{
							ProtoVer:      FedProtoVersion,
							MsgID:         NewFedMsgID(),
							ReqID:         turn.ReqID,
							TraceID:       turn.TraceID,
							Kind:          "done",
							FromHostID:    e.fedMgr.id.NodeID,
							FromSession:   canonicalSessionKeyForTab(AgyTabSummary{WTPID: wtPID, ConversationID: convID}),
							ToHostID:      peerHost.NodeID,
							ToSession:     turn.FromSession,
							PrincipalKind: FedPrincipalOwnedHost,
							HopCount:      turn.HopCount,
							MaxHops:       turn.MaxHops,
							CreatedAtMs:   e.now().UnixMilli(),
							TTLSec:        fedDefaultTTLSec,
						}
						go func(fp string, ev FedEnvelope, pay SanitizedPayload) {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							_, _, _ = e.fedMgr.SendSanitizedMessage(ctx, fp, ev, pay, false)
						}(targetFP, pushEnv, *sanitized)
					}
				}
			} else if (err != nil || sanitized == nil) && strings.HasPrefix(turn.PrincipalID, "host:") {
				// P1-1: CompleteFromStopHook returns (rec, nil, nil) on privacy BLOCK; push sanitized reject
				// using error_code/rule_id (ZERO raw secret text) so initiator transitions cleanly to REJECTED.
				targetFP := strings.TrimPrefix(turn.PrincipalID, "host:")
				if peerHost := e.fedMgr.Store().GetAuthorizedHost(targetFP); peerHost != nil {
					errCode := FedErrPrivacyBlocked
					ruleID := ""
					if doneRec != nil {
						if doneRec.ErrorCode != "" {
							errCode = doneRec.ErrorCode
						}
						ruleID = doneRec.RuleID
					} else if err != nil {
						errCode, _ = SanitizeErrorForRemote(err, FedErrPrivacyBlocked)
					}
					rejMsg := fmt.Sprintf("reply blocked by egress privacy gateway (code=%s)", errCode)
					if ruleID != "" {
						rejMsg = fmt.Sprintf("reply blocked by egress privacy gateway (code=%s, rule_id=%s)", errCode, ruleID)
					}
					rejRes := e.fedMgr.Privacy().InspectAndSanitize(rejMsg, nil)
					if rejRes.Decision != PrivacyBlock {
						pushEnv := FedEnvelope{
							ProtoVer:      FedProtoVersion,
							MsgID:         NewFedMsgID(),
							ReqID:         turn.ReqID,
							TraceID:       turn.TraceID,
							Kind:          "reject",
							FromHostID:    e.fedMgr.id.NodeID,
							FromSession:   canonicalSessionKeyForTab(AgyTabSummary{WTPID: wtPID, ConversationID: convID}),
							ToHostID:      peerHost.NodeID,
							ToSession:     turn.FromSession,
							PrincipalKind: FedPrincipalOwnedHost,
							HopCount:      turn.HopCount,
							MaxHops:       turn.MaxHops,
							CreatedAtMs:   e.now().UnixMilli(),
							TTLSec:        fedDefaultTTLSec,
						}
						go func(fp string, ev FedEnvelope, pay SanitizedPayload) {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							_, _, _ = e.fedMgr.SendSanitizedMessage(ctx, fp, ev, pay, false)
						}(targetFP, pushEnv, rejRes.Payload)
					}
				}
			}
		}
	}

	e.clearTurnAndDrain(wtPID, turn.ReqID)
}

// ForceTakeover interrupts an active cross-host turn (Ctrl-C), closes the request, clears the guard,
// and drops queued cross-host items for that tab (UI R2 one-click force interrupt & takeover).
func (e *ExistingTabExecutor) ForceTakeover(wtPID uint32) (*FedActiveTurnSummary, error) {
	if e == nil || wtPID == 0 {
		return nil, &FedProtoError{HTTPStatus: 400, Code: FedErrBadRequest, Message: "无效的 wt_pid"}
	}
	turn, _ := ReadActiveFedTurn(wtPID)
	_ = e.interruptTab(wtPID)

	e.mu.Lock()
	e.stopWatchdogLocked(wtPID)
	delete(e.busyQueues, wtPID)
	if turn != nil {
		delete(e.activeByReqID, turn.ReqID)
	}
	e.mu.Unlock()

	if turn != nil && e.fedMgr != nil {
		_, _ = e.fedMgr.ReqStore().TransitionState(turn.ReqID, "", FedReqStateClosed, "interrupted_by_user", "")
	}
	_ = ClearActiveFedTurn(wtPID)
	if e.agyMgr != nil {
		e.agyMgr.notify()
	}
	if turn != nil {
		return turn.Summary(), nil
	}
	return nil, nil
}

func (e *ExistingTabExecutor) clearTurnAndDrain(wtPID uint32, reqID string) {
	e.mu.Lock()
	e.stopWatchdogLocked(wtPID)
	if reqID != "" {
		delete(e.activeByReqID, reqID)
	}
	var nextItem *queuedFedDelivery
	if q := e.busyQueues[wtPID]; len(q) > 0 {
		item := q[0]
		nextItem = &item
		if len(q) == 1 {
			delete(e.busyQueues, wtPID)
		} else {
			e.busyQueues[wtPID] = q[1:]
		}
	}
	e.mu.Unlock()

	_ = ClearActiveFedTurn(wtPID)
	if e.agyMgr != nil {
		e.agyMgr.notify()
	}

	if nextItem != nil && e.fedMgr != nil && !e.fedMgr.Store().IsLockdown() {
		grant := e.fedMgr.Store().GetActiveExposureForSession(nextItem.grant.SessionKey)
		if grant != nil && grant.AllowsPrincipal(nextItem.principal, e.now()) {
			go func(item queuedFedDelivery, g *FedExposureGrant) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				res, derr := e.Deliver(ctx, item.principal, g, item.env, item.wrappedPayload, false)
				// P1-5: Never leave drained queued requests stuck in OPEN if delivery fails or tab is still busy.
				if derr != nil || res.Busy || !res.Accepted {
					errCode := res.ErrCode
					if errCode == "" {
						if res.Busy {
							errCode = FedErrSessionBusy
						} else if derr != nil {
							errCode, _ = SanitizeErrorForRemote(derr, "drain_deliver_failed")
						} else {
							errCode = "drain_deliver_failed"
						}
					}
					_, _ = e.fedMgr.ReqStore().TransitionState(item.env.ReqID, "", FedReqStateRejected, errCode, "")
				}
			}(*nextItem, grant)
		} else {
			_, _ = e.fedMgr.ReqStore().TransitionState(nextItem.env.ReqID, "", FedReqStateRejected, FedErrExposureClosed, "")
		}
	}
}

func (e *ExistingTabExecutor) Cancel(_ context.Context, reqID string) error {
	reqID = strings.ToUpper(strings.TrimSpace(reqID))
	e.mu.Lock()
	wtPID := e.activeByReqID[reqID]
	// Also purge from pending busy queues.
	for pid, q := range e.busyQueues {
		var kept []queuedFedDelivery
		for _, item := range q {
			if !strings.EqualFold(item.env.ReqID, reqID) {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(e.busyQueues, pid)
		} else {
			e.busyQueues[pid] = kept
		}
	}
	e.mu.Unlock()

	if wtPID != 0 {
		_ = e.interruptTab(wtPID)
		e.clearTurnAndDrain(wtPID, reqID)
	}
	return nil
}

func (e *ExistingTabExecutor) CancelByPrincipal(_ context.Context, principalID string) int {
	cancelled := 0
	var toStop []struct {
		wtPID uint32
		reqID string
	}
	e.mu.Lock()
	for reqID, pid := range e.activeByReqID {
		if st, _ := ReadActiveFedTurn(pid); st != nil && st.PrincipalID == principalID {
			toStop = append(toStop, struct {
				wtPID uint32
				reqID string
			}{wtPID: pid, reqID: reqID})
		}
	}
	for pid, q := range e.busyQueues {
		var kept []queuedFedDelivery
		for _, item := range q {
			if item.principal.PrincipalID == principalID {
				cancelled++
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(e.busyQueues, pid)
		} else {
			e.busyQueues[pid] = kept
		}
	}
	e.mu.Unlock()

	for _, item := range toStop {
		_ = e.interruptTab(item.wtPID)
		if e.fedMgr != nil {
			_, _ = e.fedMgr.ReqStore().TransitionState(item.reqID, "", FedReqStateClosed, "principal_revoked", "")
		}
		e.clearTurnAndDrain(item.wtPID, item.reqID)
		cancelled++
	}
	return cancelled
}

func (e *ExistingTabExecutor) CancelAll(_ context.Context) int {
	cancelled := 0
	var toStop []struct {
		wtPID uint32
		reqID string
	}
	e.mu.Lock()
	for reqID, pid := range e.activeByReqID {
		toStop = append(toStop, struct {
			wtPID uint32
			reqID string
		}{wtPID: pid, reqID: reqID})
	}
	for _, q := range e.busyQueues {
		cancelled += len(q)
	}
	e.busyQueues = make(map[uint32][]queuedFedDelivery)
	e.mu.Unlock()

	for _, item := range toStop {
		_ = e.interruptTab(item.wtPID)
		if e.fedMgr != nil {
			_, _ = e.fedMgr.ReqStore().TransitionState(item.reqID, "", FedReqStateClosed, "lockdown_engaged", "")
		}
		e.clearTurnAndDrain(item.wtPID, item.reqID)
		cancelled++
	}
	return cancelled
}

func (e *ExistingTabExecutor) ListExposedSessions(_ context.Context, principal FedPrincipal, gw *EgressPrivacyGateway) ([]FedExposedSessionSummary, error) {
	if e.fedMgr == nil {
		return nil, nil
	}
	now := e.now()
	tabs := e.listLiveTabs()
	tabByKey := make(map[string]AgyTabSummary, len(tabs)*2)
	for _, t := range tabs {
		if ck := canonicalSessionKeyForTab(t); ck != "" {
			tabByKey[ck] = t
		}
		if t.WTPID > 0 {
			tabByKey[fmt.Sprintf("pid:%d", t.WTPID)] = t
		}
	}

	var out []FedExposedSessionSummary
	for _, g := range e.fedMgr.Store().ListActiveExposures() {
		if !g.AllowsPrincipal(principal, now) {
			continue
		}
		item := FedExposedSessionSummary{
			SessionKey:    g.SessionKey,
			Tier:          g.Tier,
			UnsafeSoftCLI: g.UnsafeSoftCLI,
			ExpiresAtMs:   g.ExpiresAtMs,
		}
		if t, ok := tabByKey[g.SessionKey]; ok {
			item.Alias = t.Alias
			item.ShortCode = peerShortCode(t.ConversationID)
			item.Title = t.Title
			if t.Cwd != "" {
				item.WorkspaceName = filepath.Base(filepath.Clean(t.Cwd))
			}
			if t.Role != nil {
				item.RoleBadge = t.Role.Badge
			}
			turn, _ := ReadActiveFedTurn(t.WTPID)
			item.Busy = turn != nil || (t.RunState != "" && t.RunState != stateIdle)
		}
		if gw != nil {
			item.Title = gw.InspectMetadata(item.Title, g.AllowedRoots, 80)
			item.Alias = gw.InspectMetadata(item.Alias, g.AllowedRoots, 32)
			item.WorkspaceName = gw.InspectMetadata(item.WorkspaceName, g.AllowedRoots, 64)
			item.RoleBadge = gw.InspectMetadata(item.RoleBadge, g.AllowedRoots, 32)
		}
		out = append(out, item)
	}
	return out, nil
}

// --- Local Peer Send Causal Guard & Hop Propagation (P0-5) ---

// prepareLocalPeerFedCausalTurn validates local peer sends from an active_fed_turn (blocking
// read_only forwards and hop_count overflow) and builds the propagated FedActiveTurnState
// WITHOUT persisting it yet so busy-queued or pre-check-dropped messages never pollute targetPID.
func prepareLocalPeerFedCausalTurn(sourceWTPID, targetWTPID uint32, selfNodeID, sourceConvID string) (*FedActiveTurnState, error) {
	if sourceWTPID == 0 || targetWTPID == 0 {
		return nil, nil
	}
	srcTurn, err := readActiveNonExpiredFedTurn(sourceWTPID)
	if err != nil || srcTurn == nil {
		return nil, nil
	}
	if srcTurn.Tier == FedTierReadOnly {
		return nil, &FedProtoError{
			HTTPStatus: http.StatusForbidden,
			Code:       FedErrTierDenied,
			Message:    "当前会话处于跨机 read_only 受控轮次，禁止通过本地 peer send 或队列转发指令",
		}
	}
	// Note (P0-5): Do NOT exempt sourceWTPID == targetWTPID! A controlled_task session queuing
	// a prompt to itself would otherwise bypass max_hops and drain unlocked after turn completion.
	nextHop := srcTurn.HopCount + 1
	maxH := srcTurn.MaxHops
	if maxH <= 0 || maxH > fedHardMaxHops {
		maxH = fedDefaultMaxHops
	}
	if nextHop > maxH {
		return nil, &FedProtoError{
			HTTPStatus: http.StatusUnprocessableEntity,
			Code:       FedErrHopLimitExceeded,
			Message:    fmt.Sprintf("本地接力转发跨机跳数超限 (%d/%d)", nextHop, maxH),
		}
	}
	chain := append([]string(nil), srcTurn.VisitedChain...)
	if selfNodeID != "" {
		srcKey := fmt.Sprintf("pid:%d", sourceWTPID)
		if isValidConvID(sourceConvID) {
			srcKey = "conv:" + sourceConvID
		}
		entry := strings.ToLower(selfNodeID) + ":" + srcKey
		chain = append(chain, entry)
	}
	propagated := *srcTurn
	propagated.WTPID = targetWTPID
	propagated.HopCount = nextHop
	propagated.MaxHops = maxH
	propagated.VisitedChain = chain
	propagated.DoneSent = false
	return &propagated, nil
}

// enforceLocalPeerFedCausalGuard blocks local peer sends from a read_only active_fed_turn
// and propagates incremented hop_count + guard tier/roots when a controlled_task session
// forwards a message to another local session (prevents hop_count laundering).
func enforceLocalPeerFedCausalGuard(sourceWTPID, targetWTPID uint32, selfNodeID, sourceConvID string) error {
	propagated, err := prepareLocalPeerFedCausalTurn(sourceWTPID, targetWTPID, selfNodeID, sourceConvID)
	if err != nil || propagated == nil {
		return err
	}
	return WriteActiveFedTurn(*propagated)
}

// --- Tab Decoration Helper (R2 + §7.4) ---

func decorateTabsWithFedState(tabs []AgyTabSummary, fedMgr *FedManager) {
	if len(tabs) == 0 {
		return
	}
	now := time.Now()
	for i := range tabs {
		if fedMgr != nil {
			var g *FedExposureGrant
			if isValidConvID(tabs[i].ConversationID) {
				g = fedMgr.Store().GetActiveExposureForSession("conv:" + strings.TrimSpace(tabs[i].ConversationID))
			}
			if g == nil && tabs[i].WTPID > 0 {
				g = fedMgr.Store().GetActiveExposureForSession(fmt.Sprintf("pid:%d", tabs[i].WTPID))
			}
			if g != nil {
				tabs[i].FedExposure = fedExposureSummaryFromGrant(g, now)
			}
		}
		if tabs[i].WTPID > 0 {
			if turn, _ := ReadActiveFedTurn(tabs[i].WTPID); turn != nil {
				tabs[i].ActiveFedTurn = turn.Summary()
			}
		}
	}
}

// --- Parse @host/target cross-host selector ---

// ParseCrossHostSelector parses "@<host>/<session>" or "<host>/<session>" into (hostSelector, sessionSelector).
// Returns ok=false for local selectors (no '/').
func ParseCrossHostSelector(raw string) (hostSel, sessSel string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "/") {
		return "", "", false
	}
	s = strings.TrimPrefix(s, "@")
	idx := strings.IndexByte(s, '/')
	if idx <= 0 || idx >= len(s)-1 {
		return "", "", false
	}
	hostSel = strings.TrimSpace(s[:idx])
	sessSel = strings.TrimSpace(s[idx+1:])
	if hostSel == "" || sessSel == "" {
		return "", "", false
	}
	return hostSel, sessSel, true
}

func formatSessionRefForWire(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "conv:") || strings.HasPrefix(low, "pid:") || strings.HasPrefix(low, "alias:") || strings.HasPrefix(low, "short:") {
		return s
	}
	if strings.HasPrefix(s, "#") {
		return "short:" + strings.TrimPrefix(s, "#")
	}
	if strings.HasPrefix(s, "@") {
		return "alias:" + strings.TrimPrefix(s, "@")
	}
	if _, err := strconv.ParseUint(s, 10, 32); err == nil {
		return "pid:" + s
	}
	return "alias:" + s
}

// prepareAndValidateExposureGrant enforces P1-2 & M3-FIX principal normalization before persisting an exposure grant:
//   - Requires target active session to exist on this host (when exec is wired)
//   - Determines CLIProvider authoritatively from live tab (never trusts client-supplied provider)
//   - Verifies hard-hook CLI (agy/claude) actually has enabled iFlyTerm PreToolUse hook installed
//   - Requires non-empty AllowedRoots (auto-derived from tab.Cwd when omitted)
//   - Normalizes AllowedPrincipals (@handle / handle / raw 64-hex -> "host:<64-lower-hex>") and fails closed on unknown principals
func prepareAndValidateExposureGrant(store *FedStore, exec *ExistingTabExecutor, grant *FedExposureGrant) error {
	if grant == nil || strings.TrimSpace(grant.SessionKey) == "" {
		return &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: FedErrBadRequest, Message: "缺少目标会话标识 session_key"}
	}
	if exec != nil {
		if ck := exec.ResolveCanonicalSessionKey(grant.SessionKey); ck != "" {
			grant.SessionKey = ck
		}
		tab, ok := exec.findTabForSessionKey(grant.SessionKey)
		if !ok || tab == nil {
			return &FedProtoError{HTTPStatus: http.StatusNotFound, Code: FedErrNotFound, Message: "目标活跃会话不存在，无法开启跨机暴露"}
		}
		// Authoritatively derive CLIProvider from live tab so callers cannot spoof agy/claude on soft CLIs.
		grant.CLIProvider = strings.ToLower(strings.TrimSpace(tab.Provider))
		if len(grant.AllowedRoots) == 0 && strings.TrimSpace(tab.Cwd) != "" {
			if wr := findGitWorktreeRoot(tab.Cwd); wr != "" {
				grant.AllowedRoots = []string{wr}
			} else {
				grant.AllowedRoots = []string{filepath.Clean(tab.Cwd)}
			}
		}
	}
	if IsHardHookCLI(grant.CLIProvider) {
		if err := verifyHardHookInstalledFn(grant.CLIProvider); err != nil {
			return err
		}
	}
	if len(grant.AllowedRoots) == 0 {
		return &FedProtoError{HTTPStatus: http.StatusBadRequest, Code: "invalid_allowed_roots", Message: "必须明确指定非空工作区目录围栏 allowed_roots"}
	}
	if len(grant.AllowedPrincipals) > 0 {
		seen := make(map[string]bool, len(grant.AllowedPrincipals))
		normalized := make([]string, 0, len(grant.AllowedPrincipals))
		for _, raw := range grant.AllowedPrincipals {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			low := strings.ToLower(item)
			var canon string
			switch {
			case strings.HasPrefix(low, "host:") && relayproto.IsLowerHex(strings.TrimPrefix(low, "host:"), 64):
				canon = low
			case relayproto.IsLowerHex(low, 64):
				canon = "host:" + low
			default:
				if store == nil {
					return &FedProtoError{
						HTTPStatus: http.StatusBadRequest,
						Code:       "invalid_principal",
						Message:    fmt.Sprintf("无效的授权主体 %q：必须为 host:<64位指纹> 或已配对主机别名", item),
					}
				}
				h, err := store.ResolveHost(item)
				if err != nil || h == nil || !relayproto.IsLowerHex(h.HostFP, 64) {
					return &FedProtoError{
						HTTPStatus: http.StatusBadRequest,
						Code:       "invalid_principal",
						Message:    fmt.Sprintf("无效的授权主体 %q：未找到对应已配对主机", item),
					}
				}
				canon = "host:" + strings.ToLower(h.HostFP)
			}
			if !seen[canon] {
				seen[canon] = true
				normalized = append(normalized, canon)
			}
		}
		if len(normalized) == 0 {
			return &FedProtoError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "invalid_principal",
				Message:    "指定的授权主机列表无效，请重新选择已配对主机",
			}
		}
		grant.AllowedPrincipals = normalized
	}
	return nil
}

// --- Business Control Plane HTTP Routes (/api/fed/*, §7.2 B + UI R1~R3) ---

func registerFedControlRoutes(
	mux *http.ServeMux,
	fedMgr *FedManager,
	exec *ExistingTabExecutor,
	relayMgr *RelayManager,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	uiNonces *fedUINonceManager,
	webToken string,
	noAuth bool,
) {
	if mux == nil || fedMgr == nil {
		return
	}
	privAuth := func(w http.ResponseWriter, r *http.Request) bool {
		return requireFedPrivilegedAuth(w, r, checkAuth, relayMgr, uiNonces, webToken, noAuth)
	}

	if uiNonces != nil && strings.TrimSpace(webToken) != "" {
		uiNonces.SetWebToken(webToken)
	}
	if exec != nil && exec.agyMgr != nil && uiNonces != nil {
		exec.agyMgr.SetUINonces(uiNonces)
	}

	// POST /api/fed/ui-session/bootstrap: mint a single-use short-lived (60s) memory-only
	// browser bootstrap ticket ONLY when authenticated by verified mobile mTLS or independent
	// admin.json CLI (never reachable with static web.json Bearer/Cookie alone).
	mux.HandleFunc("/api/fed/ui-session/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		allowed := false
		if verifyLoopbackAdminHeader(r) {
			allowed = true
		} else if ra, ok := RelayAuthFromContext(r.Context()); ok && ra.IsMobileMTLS() && relayMgr != nil && relayMgr.IsDeviceAuthorized(ra.MobileDeviceFP) {
			allowed = true
		}
		if !allowed {
			writeFedJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"code":    FedErrForbiddenLoopbackToken,
				"message": "仅允许本机 admin.json 管理面或已授权手机 mTLS 签发浏览器特权会话票据",
			})
			return
		}
		if uiNonces == nil {
			writeFedJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok":      false,
				"code":    "internal_error",
				"message": "UI 会话管理器未初始化",
			})
			return
		}
		ticket := uiNonces.IssueBootstrapTicket()
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"ui_ticket":      ticket,
			"expires_in_sec": int(fedUIBootstrapTTL.Seconds()),
		})
	})

	// GET /api/fed/hosts (UI R1: reachable + transport + circuit_cooldown_sec + lockdown)
	mux.HandleFunc("/api/fed/hosts", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		views := fedMgr.HostStatusViews(nil)
		cfg := fedMgr.Store().Config()
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"self_node_id":     fedMgr.id.NodeID,
			"self_host_label":  fedMgr.hostLabel,
			"lockdown":         cfg.Lockdown,
			"lockdown_at_ms":   cfg.LockdownAtMs,
			"lockdown_reason":  cfg.LockdownReason,
			"hosts":            views,
		})
	})

	// POST /api/fed/hosts/alias ★
	mux.HandleFunc("/api/fed/hosts/alias", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Host      string `json:"host"`
			NewHandle string `json:"new_handle"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效 JSON"})
			return
		}
		updated, err := fedMgr.Store().RenameHostHandle(req.Host, req.NewHandle)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "host": updated})
	})

	// POST /api/fed/hosts/revoke ★
	mux.HandleFunc("/api/fed/hosts/revoke", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Host string `json:"host"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效 JSON"})
			return
		}
		revoked, err := fedMgr.RevokeHost(req.Host)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrNotFound)
			writeFedJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "host": revoked})
	})

	// POST /api/fed/lockdown ★
	mux.HandleFunc("/api/fed/lockdown", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Lockdown bool   `json:"lockdown"`
			Reason   string `json:"reason"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效 JSON"})
			return
		}
		cfg, err := fedMgr.SetLockdown(req.Lockdown, req.Reason)
		if err != nil {
			writeFedJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "internal_error", "message": err.Error()})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
	})

	// GET /api/fed/hosts/{handle}/sessions
	mux.HandleFunc("/api/fed/hosts/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/fed/hosts/")
		if !strings.HasSuffix(rest, "/sessions") {
			http.NotFound(w, r)
			return
		}
		handle := strings.TrimSuffix(rest, "/sessions")
		handle, _ = url.PathUnescape(handle)
		host, err := fedMgr.Store().ResolveHost(handle)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrNotFound)
			writeFedJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://fed.iflyterm.internal/fed/v1/sessions", nil)
		resp, trKind, derr := fedMgr.DoFedRequest(r.Context(), host.HostFP, req)
		if derr != nil {
			status := http.StatusBadGateway
			code := "remote_unreachable"
			if pe, ok := derr.(*FedProtoError); ok {
				status = pe.HTTPStatus
				code = pe.Code
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": derr.Error()})
			return
		}
		defer resp.Body.Close()
		var remoteBody struct {
			OK       bool                       `json:"ok"`
			Sessions []FedExposedSessionSummary `json:"sessions"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&remoteBody)
		writeFedJSON(w, resp.StatusCode, map[string]any{
			"ok":        remoteBody.OK,
			"host":      host.Handle,
			"transport": trKind,
			"sessions":  remoteBody.Sessions,
		})
	})

	// GET /api/fed/exposures & POST /api/fed/exposures ★
	mux.HandleFunc("/api/fed/exposures", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if !checkAuth(w, r) {
				return
			}
			writeFedJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"exposures": fedMgr.Store().ListActiveExposures(),
			})
		case http.MethodPost:
			if !privAuth(w, r) {
				return
			}
			var grant FedExposureGrant
			if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&grant); err != nil {
				writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效暴露策略 JSON"})
				return
			}
			if perr := prepareAndValidateExposureGrant(fedMgr.Store(), exec, &grant); perr != nil {
				status := http.StatusBadRequest
				code := FedErrBadRequest
				msg := perr.Error()
				if pe, ok := perr.(*FedProtoError); ok {
					if pe.HTTPStatus > 0 {
						status = pe.HTTPStatus
					}
					code = pe.Code
					msg = pe.Message
				}
				writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": msg})
				return
			}
			saved, err := fedMgr.Store().SetExposure(&grant)
			if err != nil {
				code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
				writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": code, "message": msg})
				return
			}
			if exec != nil && exec.agyMgr != nil {
				exec.agyMgr.notify()
			}
			writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "exposure": saved})
		default:
			http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		}
	})

	// DELETE /api/fed/exposures/{grant_id} ★
	mux.HandleFunc("/api/fed/exposures/", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodDelete {
			http.Error(w, "DELETE only", http.StatusMethodNotAllowed)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/fed/exposures/")
		id, _ = url.PathUnescape(id)
		if exec != nil && !strings.HasPrefix(strings.ToLower(id), "exp_") {
			if ck := exec.ResolveCanonicalSessionKey(id); ck != "" {
				id = ck
			}
		}
		removed, err := fedMgr.Store().RevokeExposure(id)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		if exec != nil && exec.agyMgr != nil {
			exec.agyMgr.notify()
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
	})

	// POST /api/fed/turns/{wt_pid}/takeover ★ (UI R2 one-click force interrupt & takeover)
	mux.HandleFunc("/api/fed/turns/", func(w http.ResponseWriter, r *http.Request) {
		if !privAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/fed/turns/")
		if !strings.HasSuffix(rest, "/takeover") {
			http.NotFound(w, r)
			return
		}
		pidStr := strings.TrimSuffix(rest, "/takeover")
		pidVal, err := strconv.ParseUint(pidStr, 10, 32)
		if err != nil || pidVal == 0 || exec == nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效的 wt_pid"})
			return
		}
		summary, terr := exec.ForceTakeover(uint32(pidVal))
		if terr != nil {
			code, msg := SanitizeErrorForRemote(terr, FedErrBadRequest)
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "interrupted_turn": summary})
	})

	// POST /api/fed/send (outbound cross-host send: enforces EgressPrivacyGateway, causal chain, UpsertOutbound PrincipalID)
	mux.HandleFunc("/api/fed/send", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, fedHardMaxMsgBytes+16*1024)
		var req struct {
			Target        string `json:"target"` // "@host/alias" | "@host/#short"
			Host          string `json:"host"`
			Session       string `json:"session"`
			Text          string `json:"text"`
			Kind          string `json:"kind"` // "req" | "ack" | "ping" | "done" | "note"
			ReqID         string `json:"req_id"`
			Tier          string `json:"tier"`
			TTLSec        int    `json:"ttl_sec"`
			QueueIfBusy   bool   `json:"queue_if_busy"`
			SourceWTPID   uint32 `json:"source_wt_pid"`
			SourceSession string `json:"source_session"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "无效跨机发送 JSON"})
			return
		}
		// P0-3: Fail-Closed when non-human loopback/agent caller omits source_wt_pid/source_session while any active guard exists.
		if cerr := enforceMissingFedSourceIdentityWithUI(r, uiNonces, req.SourceWTPID, req.SourceSession); cerr != nil {
			code, msg := SanitizeErrorForRemote(cerr, "fed_causal_identity_missing")
			writeFedJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		hostSel := strings.TrimSpace(req.Host)
		sessSel := strings.TrimSpace(req.Session)
		if req.Target != "" {
			if hs, ss, ok := ParseCrossHostSelector(req.Target); ok {
				hostSel = hs
				sessSel = ss
			}
		}
		if hostSel == "" || sessSel == "" {
			writeFedJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": FedErrBadRequest, "message": "目标格式应为 @<host>/<session>"})
			return
		}
		targetHost, err := fedMgr.Store().ResolveHost(hostSel)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrNotFound)
			writeFedJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}

		kind := strings.ToLower(strings.TrimSpace(req.Kind))
		if kind == "" {
			kind = "req"
		}
		reqID := strings.ToUpper(strings.TrimSpace(req.ReqID))
		if reqID == "" {
			rnd, _ := relayproto.RandomHex(3)
			reqID = fmt.Sprintf("REQ-%s-%s", strings.ToUpper(fedMgr.id.NodeID[:4]), strings.ToUpper(rnd))
		}
		tier := strings.ToLower(strings.TrimSpace(req.Tier))
		if tier == "" && kind == "req" {
			tier = FedTierReadOnly
		}

		fromSess := strings.TrimSpace(req.SourceSession)
		if fromSess == "" && req.SourceWTPID > 0 {
			fromSess = fmt.Sprintf("pid:%d", req.SourceWTPID)
			if exec != nil {
				if ck := exec.ResolveCanonicalSessionKey(fromSess); ck != "" {
					fromSess = ck
				}
			}
		}
		env := FedEnvelope{
			ProtoVer:       FedProtoVersion,
			MsgID:          NewFedMsgID(),
			ReqID:          reqID,
			TraceID:        NewFedTraceID(),
			Kind:           kind,
			FromHostID:     fedMgr.id.NodeID,
			FromHostHandle: fedMgr.hostLabel,
			FromSession:    fromSess,
			ToHostID:       targetHost.NodeID,
			ToSession:      formatSessionRefForWire(sessSel),
			PrincipalKind:  FedPrincipalOwnedHost,
			RequestedTier:  tier,
			HopCount:       0,
			MaxHops:        fedDefaultMaxHops,
			CreatedAtMs:    fedMgr.now().UnixMilli(),
			TTLSec:         req.TTLSec,
		}
		if env.TTLSec <= 0 {
			env.TTLSec = fedDefaultTTLSec
		}

		// Causal propagation & read_only outbound restriction when caller is inside an active_fed_turn.
		var allowedRoots []string
		if req.SourceWTPID > 0 {
			if srcTurn, _ := readActiveNonExpiredFedTurn(req.SourceWTPID); srcTurn != nil {
				allowedRoots = srcTurn.AllowedRoots
				targetPrincipal := "host:" + targetHost.HostFP
				isReplyToOrigin := (kind == "ack" || kind == "done") &&
					strings.EqualFold(reqID, srcTurn.ReqID) &&
					(srcTurn.PrincipalID == "" || strings.EqualFold(srcTurn.PrincipalID, targetPrincipal))
				if srcTurn.Tier == FedTierReadOnly && !isReplyToOrigin {
					writeFedJSON(w, http.StatusForbidden, map[string]any{
						"ok":      false,
						"code":    FedErrTierDenied,
						"message": "read_only 跨机轮次仅允许向原发起主机回传当前 req_id 的 ack/done，禁止发起新跨机请求或外发给其他主机",
					})
					return
				}
				if !isReplyToOrigin {
					if cerr := DeriveCascadedEnvelope(srcTurn, fedMgr.id.NodeID, env.FromSession, &env); cerr != nil {
						code, msg := SanitizeErrorForRemote(cerr, FedErrHopLimitExceeded)
						writeFedJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "code": code, "message": msg})
						return
					}
				} else {
					env.TraceID = srcTurn.TraceID
					env.HopCount = srcTurn.HopCount
					env.MaxHops = srcTurn.MaxHops
					// P0-5: Mark DoneSent WITHOUT clearing the wt_pid guard file!
					if kind == "done" {
						_ = MarkActiveFedTurnDoneSent(req.SourceWTPID, reqID)
					}
				}
			}
		}

		// Mandatory EgressPrivacyGateway check before leaving host.
		privRes := fedMgr.Privacy().InspectAndSanitize(req.Text, allowedRoots)
		if privRes.Decision == PrivacyBlock {
			if fedMgr.Audit() != nil {
				fpShort := targetHost.HostFP
				if len(fpShort) > 8 {
					fpShort = fpShort[:8]
				}
				_ = fedMgr.Audit().Append(FedAuditEntry{
					TS:                  fedMgr.now().UnixMilli(),
					Direction:           "outbound",
					ReqID:               env.ReqID,
					MsgID:               env.MsgID,
					TraceID:             env.TraceID,
					Hop:                 env.HopCount,
					MaxHops:             env.MaxHops,
					PeerKind:            FedPrincipalOwnedHost,
					PeerHostFPShort:     fpShort,
					PeerHandle:          targetHost.Handle,
					Decision:            string(PrivacyBlock),
					RuleIDs:             privRes.RuleIDs,
					PayloadSHA256Prefix: privRes.SHA256Prefix,
					ErrorCode:           FedErrPrivacyBlocked,
				})
			}
			writeFedJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"ok":         false,
				"error_code": FedErrPrivacyBlocked,
				"code":       FedErrPrivacyBlocked,
				"rule_id":    privRes.RuleID,
				"message":    privRes.Message,
			})
			return
		}

		// Record outbound job BEFORE sending with PrincipalID = "host:" + targetHost.HostFP
		// so inbound Push ack/done from targetHost matches ownership strictly (M2 invariant!).
		if kind == "req" {
			fedMgr.ReqStore().UpsertOutbound(FedReqRecord{
				ReqID:         env.ReqID,
				TraceID:       env.TraceID,
				State:         FedReqStateQueued,
				PrincipalID:   "host:" + targetHost.HostFP,
				PeerHandle:    targetHost.Handle,
				TargetSession: env.ToSession,
				Tier:          env.RequestedTier,
				HopCount:      env.HopCount,
				MaxHops:       env.MaxHops,
				ExpiresAtMs:   fedMgr.now().UnixMilli() + int64(env.TTLSec)*1000,
			})
		}

		outResp, trKind, sendErr := fedMgr.SendSanitizedMessage(r.Context(), targetHost.HostFP, env, privRes.Payload, req.QueueIfBusy)
		if sendErr != nil {
			status := http.StatusBadGateway
			code := "send_failed"
			ruleID := ""
			if pe, ok := sendErr.(*FedProtoError); ok {
				status = pe.HTTPStatus
				code = pe.Code
				ruleID = pe.RuleID
			}
			if kind == "req" {
				nextSt := FedReqStateFailed
				if status == http.StatusConflict || status == http.StatusForbidden || status == http.StatusUnprocessableEntity {
					nextSt = FedReqStateRejected
				}
				_, _ = fedMgr.ReqStore().TransitionState(env.ReqID, "", nextSt, code, ruleID)
			}
			respMap := map[string]any{
				"ok":        false,
				"req_id":    env.ReqID,
				"code":      code,
				"rule_id":   ruleID,
				"transport": trKind,
				"message":   sendErr.Error(),
			}
			if outResp != nil && outResp.RunState != "" {
				respMap["run_state"] = outResp.RunState
			}
			writeFedJSON(w, status, respMap)
			return
		}

		if kind == "req" {
			_, _ = fedMgr.ReqStore().TransitionState(env.ReqID, "", FedReqStateOpen, "", "")
		} else if kind == "done" {
			_, _ = fedMgr.ReqStore().SetResultDone(env.ReqID, "", privRes.Payload)
		}

		writeFedJSON(w, http.StatusAccepted, map[string]any{
			"ok":                true,
			"req_id":            env.ReqID,
			"state":             outResp.State,
			"event_seq":         outResp.EventSeq,
			"queued":            outResp.Queued,
			"transport":         trKind,
			"privacy_decision":  privRes.Decision,
			"redaction_summary": privRes.Redactions,
			"rule_ids":          privRes.RuleIDs,
		})
	})

	// GET /api/fed/reqs
	mux.HandleFunc("/api/fed/reqs", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		writeFedJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"reqs": fedMgr.ReqStore().ListReqs(limit),
		})
	})

	// GET /api/fed/reqs/{req_id} & POST /api/fed/reqs/{req_id}/cancel
	mux.HandleFunc("/api/fed/reqs/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/fed/reqs/")
		if rest == "" {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(rest, "/cancel") {
			if r.Method != http.MethodPost {
				http.Error(w, "POST only", http.StatusMethodNotAllowed)
				return
			}
			reqID := strings.TrimSuffix(rest, "/cancel")
			remoteHostSel := strings.TrimSpace(r.URL.Query().Get("remote"))
			rec, _ := fedMgr.ReqStore().TransitionState(reqID, "", FedReqStateClosed, "cancelled_by_user", "")
			if remoteHostSel == "" && rec != nil {
				remoteHostSel = rec.PeerHandle
			}
			if remoteHostSel != "" {
				if h, herr := fedMgr.Store().ResolveHost(remoteHostSel); herr == nil {
					creq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://fed.iflyterm.internal/fed/v1/reqs/"+url.PathEscape(reqID)+"/cancel", nil)
					if cresp, _, cerr := fedMgr.DoFedRequest(r.Context(), h.HostFP, creq); cerr == nil && cresp != nil {
						_, _ = io.Copy(io.Discard, io.LimitReader(cresp.Body, 4096))
						cresp.Body.Close()
					}
				}
			}
			if exec != nil {
				_ = exec.Cancel(r.Context(), reqID)
			}
			writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "req": rec})
			return
		}

		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		reqID := strings.ToUpper(strings.TrimSpace(rest))
		localRec, _ := fedMgr.ReqStore().GetForPrincipal(reqID, "")
		remoteHostSel := strings.TrimSpace(r.URL.Query().Get("remote"))
		if remoteHostSel == "" && localRec != nil && !isFedReqTerminal(localRec.State) {
			remoteHostSel = localRec.PeerHandle
		}
		if remoteHostSel != "" {
			if h, herr := fedMgr.Store().ResolveHost(remoteHostSel); herr == nil {
				preq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://fed.iflyterm.internal/fed/v1/reqs/"+url.PathEscape(reqID), nil)
				if presp, _, perr := fedMgr.DoFedRequest(r.Context(), h.HostFP, preq); perr == nil && presp != nil {
					var remoteOut struct {
						OK  bool          `json:"ok"`
						Req *FedReqRecord `json:"req"`
					}
					_ = json.NewDecoder(io.LimitReader(presp.Body, 64*1024)).Decode(&remoteOut)
					presp.Body.Close()
					if presp.StatusCode == http.StatusOK && remoteOut.Req != nil {
						writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "req": remoteOut.Req, "source": "remote"})
						return
					}
				}
			}
		}
		if localRec == nil {
			writeFedJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": FedErrNotFound, "message": "未找到对应跨机请求"})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "req": localRec, "source": "local"})
	})

	// GET /api/fed/audit
	mux.HandleFunc("/api/fed/audit", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		tail, _ := strconv.Atoi(q.Get("tail"))
		entries, err := fedMgr.Audit().Query(FedAuditQuery{
			Tail:       tail,
			ReqID:      q.Get("req_id"),
			PeerHandle: q.Get("host"),
			Decision:   q.Get("decision"),
			Direction:  q.Get("direction"),
			PeerKind:   q.Get("principal_kind"),
		})
		if err != nil {
			writeFedJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": entries})
	})

	// M3.5: controlled_task two-phase pre-approval routes + mobile mTLS dual-host_fp bridged pairing routes.
	registerFedM35Routes(mux, fedMgr, exec, relayMgr, checkAuth, privAuth)
}

// --- Admin Plane Routes (/admin/fed/* on isolated RelayAdminServer 127.0.0.1:0, §7.2 A) ---

func registerFedAdminRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, fedMgr *FedManager, exec *ExistingTabExecutor) {
	if mux == nil || fedMgr == nil {
		return
	}

	mux.HandleFunc("/admin/fed/pair/start", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			TTLSec int `json:"ttl_sec"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
		ttl := time.Duration(req.TTLSec) * time.Second
		res, err := fedMgr.StartHostPairing(ttl)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			if pe, ok := err.(*FedProtoError); ok {
				status = pe.HTTPStatus
				code = pe.Code
			}
			writeAdminJSON(w, status, map[string]any{"ok": false, "error_code": code, "error": err.Error()})
			return
		}
		writeAdminJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/admin/fed/pair/status", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		writeAdminJSON(w, http.StatusOK, fedMgr.HostPairStatus())
	}))

	mux.HandleFunc("/admin/fed/pair/accept", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			URI    string `json:"uri"`
			Handle string `json:"handle"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error_code": FedErrBadRequest, "error": "invalid json"})
			return
		}
		host, err := fedMgr.AcceptHostPairing(r.Context(), req.URI, req.Handle)
		if err != nil {
			status := http.StatusBadRequest
			code := FedErrBadRequest
			if pe, ok := err.(*FedProtoError); ok {
				status = pe.HTTPStatus
				code = pe.Code
			}
			writeAdminJSON(w, status, map[string]any{"ok": false, "error_code": code, "error": RedactFedPairURI(err.Error())})
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "host": host})
	}))

	mux.HandleFunc("/admin/fed/hosts", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		cfg := fedMgr.Store().Config()
		writeAdminJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"self_node_id":    fedMgr.id.NodeID,
			"self_host_label": fedMgr.hostLabel,
			"lockdown":        cfg.Lockdown,
			"lockdown_at_ms":  cfg.LockdownAtMs,
			"hosts":           fedMgr.HostStatusViews(nil),
			"paired":          fedMgr.Store().ListPairedHosts(false),
		})
	}))

	mux.HandleFunc("/admin/fed/hosts/alias", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Host      string `json:"host"`
			NewHandle string `json:"new_handle"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
			return
		}
		updated, err := fedMgr.Store().RenameHostHandle(req.Host, req.NewHandle)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error_code": code, "error": msg})
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "host": updated})
	}))

	mux.HandleFunc("/admin/fed/hosts/revoke", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Host string `json:"host"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
			return
		}
		revoked, err := fedMgr.RevokeHost(req.Host)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrNotFound)
			writeAdminJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error_code": code, "error": msg})
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "host": revoked})
	}))

	mux.HandleFunc("/admin/fed/lockdown", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "config": fedMgr.Store().Config()})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Lockdown bool   `json:"lockdown"`
			Reason   string `json:"reason"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
			return
		}
		cfg, err := fedMgr.SetLockdown(req.Lockdown, req.Reason)
		if err != nil {
			writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
	}))

	mux.HandleFunc("/admin/fed/exposures", auth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "exposures": fedMgr.Store().ListActiveExposures()})
		case http.MethodPost:
			var grant FedExposureGrant
			if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&grant); err != nil {
				writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return
			}
			if perr := prepareAndValidateExposureGrant(fedMgr.Store(), exec, &grant); perr != nil {
				status := http.StatusBadRequest
				code := FedErrBadRequest
				msg := perr.Error()
				if pe, ok := perr.(*FedProtoError); ok {
					if pe.HTTPStatus > 0 {
						status = pe.HTTPStatus
					}
					code = pe.Code
					msg = pe.Message
				}
				writeAdminJSON(w, status, map[string]any{"ok": false, "error_code": code, "error": msg})
				return
			}
			saved, err := fedMgr.Store().SetExposure(&grant)
			if err != nil {
				code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
				writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error_code": code, "error": msg})
				return
			}
			if exec != nil && exec.agyMgr != nil {
				exec.agyMgr.notify()
			}
			writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "exposure": saved})
		case http.MethodDelete:
			removed, err := fedMgr.Store().RevokeAllExposures()
			if err != nil {
				writeAdminJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if exec != nil && exec.agyMgr != nil {
				exec.agyMgr.notify()
			}
			writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
		default:
			http.Error(w, "GET/POST/DELETE only", http.StatusMethodNotAllowed)
		}
	}))

	mux.HandleFunc("/admin/fed/exposures/", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "DELETE only", http.StatusMethodNotAllowed)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/fed/exposures/")
		id, _ = url.PathUnescape(id)
		if exec != nil && !strings.HasPrefix(strings.ToLower(id), "exp_") {
			if ck := exec.ResolveCanonicalSessionKey(id); ck != "" {
				id = ck
			}
		}
		removed, err := fedMgr.Store().RevokeExposure(id)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, FedErrBadRequest)
			writeAdminJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error_code": code, "error": msg})
			return
		}
		if exec != nil && exec.agyMgr != nil {
			exec.agyMgr.notify()
		}
		writeAdminJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
	}))
}

// loadLocalTokensForPrivacyGateway collects local daemon tokens (web-token, hook-token, admin.json token)
// so EgressPrivacyGateway hard-blocks them if they ever appear in outbound cross-host text.
func loadLocalTokensForPrivacyGateway(webToken, adminToken string) []string {
	var toks []string
	add := func(s string) {
		if t := strings.TrimSpace(s); len(t) >= 12 {
			toks = append(toks, t)
		}
	}
	add(webToken)
	add(adminToken)
	if raw, err := os.ReadFile(filepath.Join(stateRootDir(), "hook-token")); err == nil {
		add(string(raw))
	}
	return toks
}
