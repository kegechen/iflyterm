package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"wt-mirror/internal/relayproto"
)

// RelayTransportKind strongly differentiates mobile mTLS transports from Web gateway tunnels
// so a web session can NEVER implicitly satisfy mobile-only authorization checks (P0-1).
type RelayTransportKind string

const (
	RelayTransportMobileRelay RelayTransportKind = "mobile_relay"
	RelayTransportMobileP2P   RelayTransportKind = "mobile_p2p"
	RelayTransportWeb         RelayTransportKind = "web_gateway"
)

type relayDeviceCtxKeyType struct{}

var relayDeviceCtxKey = relayDeviceCtxKeyType{}

// RelayAuthContext is injected via ConnContext into requests arriving through a verified
// mTLS Relay, P2P, or Web gateway stream. Mobile and Web fields are strictly disjoint.
type RelayAuthContext struct {
	Transport      RelayTransportKind
	MobileDeviceID string // Only populated for RelayTransportMobileRelay / RelayTransportMobileP2P
	MobileDeviceFP string // Only populated for RelayTransportMobileRelay / RelayTransportMobileP2P
	WebSessionID   string // Only populated for RelayTransportWeb
	GatewayFP      string // Only populated for RelayTransportWeb
}

// IsMobileMTLS returns true iff the request arrived over a verified paired mobile mTLS tunnel.
func (a RelayAuthContext) IsMobileMTLS() bool {
	return (a.Transport == RelayTransportMobileRelay || a.Transport == RelayTransportMobileP2P) && a.MobileDeviceFP != ""
}

// IsWebGateway returns true iff the request arrived over a verified temporary web gateway mTLS tunnel.
func (a RelayAuthContext) IsWebGateway() bool {
	return a.Transport == RelayTransportWeb && a.WebSessionID != "" && a.GatewayFP != ""
}

// relayStreamAddr implements net.Addr for streams arriving from Relay, P2P, or Web gateway.
type relayStreamAddr struct {
	peerID    string
	transport RelayTransportKind
}

func (a relayStreamAddr) Network() string {
	switch a.transport {
	case RelayTransportMobileP2P:
		return "p2p-mtls"
	case RelayTransportWeb:
		return "web-mtls"
	default:
		return "relay-mtls"
	}
}

func (a relayStreamAddr) String() string {
	switch a.transport {
	case RelayTransportMobileP2P:
		return "p2p://" + a.peerID
	case RelayTransportWeb:
		return "web://" + a.peerID
	default:
		return "relay://" + a.peerID
	}
}

type relayStreamConn struct {
	net.Conn
	transport      RelayTransportKind
	mobileDeviceID string
	mobileDeviceFP string
	webSessionID   string
	gatewayFP      string
}

func (c *relayStreamConn) RemoteAddr() net.Addr {
	peerID := c.mobileDeviceID
	if c.transport == RelayTransportWeb {
		peerID = c.webSessionID
	}
	return relayStreamAddr{peerID: peerID, transport: c.transport}
}

// chanListener is a panic-safe net.Listener fed by accepted yamux streams.
type chanListener struct {
	connCh chan net.Conn
	done   chan struct{}
	once   sync.Once
}

func newChanListener(buf int) *chanListener {
	if buf <= 0 {
		buf = 64
	}
	return &chanListener{
		connCh: make(chan net.Conn, buf),
		done:   make(chan struct{}),
	}
}

func (l *chanListener) Enqueue(c net.Conn) bool {
	select {
	case <-l.done:
		_ = c.Close()
		return false
	case l.connCh <- c:
		return true
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case c := <-l.connCh:
		return c, nil
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() {
		close(l.done)
	})
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return relayStreamAddr{peerID: "listener", transport: RelayTransportMobileRelay}
}

type activeRelaySession struct {
	deviceID  string
	deviceFP  string
	sess      *yamux.Session
	tlsConn   *tls.Conn
	outerWS   *websocket.Conn
	cancel    context.CancelFunc
	createdAt time.Time
}

func (s *activeRelaySession) closeAll() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.sess != nil {
		_ = s.sess.Close()
	}
	if s.tlsConn != nil {
		_ = s.tlsConn.Close()
	}
	if s.outerWS != nil {
		_ = s.outerWS.CloseNow()
	}
}

type activePairing struct {
	code        string
	createdAt   time.Time
	expiresAt   time.Time
	attempts    int
	maxAttempts int
	lastAttempt time.Time
	inFlight    bool
	consumed    bool
	locked      bool
	pairedDev   *AuthorizedDevice
	doneCh      chan struct{}
	closeOnce   sync.Once
}

func (p *activePairing) finish() {
	p.closeOnce.Do(func() {
		close(p.doneCh)
	})
}

// RelayConnectError carries structured terminal error codes from Relay server (e.g. 4009/4010/4011).
type RelayConnectError struct {
	Code       string
	Message    string
	MaxHosts   int
	BoundCount int
}

func (e *RelayConnectError) Error() string {
	msg := relayproto.RedactSecrets(strings.TrimSpace(e.Message))
	if msg != "" {
		return msg
	}
	switch e.Code {
	case "host_limit_reached":
		if e.MaxHosts > 0 {
			return fmt.Sprintf("已达免费版绑定主机上限（%d/%d 台），请先解绑一台旧主机", e.BoundCount, e.MaxHosts)
		}
		return "已达绑定主机上限，请先解绑一台旧主机"
	case "unbound":
		return "此电脑已从手机端解绑，请重新执行 iflyterm pair --relay 绑定"
	case "token_expired":
		return "中转通行证已过期，请执行 iflyterm relay login 或 iflyterm relay refresh 续期"
	case "revoked":
		return "中转通行证已被吊销，请执行 iflyterm relay login 重新登录"
	default:
		if e.Code != "" {
			return "relay error: " + e.Code
		}
		return "relay connection error"
	}
}

func isTerminalRelayCode(code string) bool {
	switch code {
	case "host_limit_reached", "unbound", "token_expired", "revoked", "invalid_relay_url":
		return true
	default:
		return false
	}
}

// RelayStatusSnapshot summarizes current PC Relay tunnel state.
type RelayStatusSnapshot struct {
	Enabled         bool      `json:"enabled"`
	Connected       bool      `json:"connected"`
	RelayURL        string    `json:"relay_url"`
	NodeID          string    `json:"node_id"`
	PCFP            string    `json:"pc_fp"`
	ActiveSessions    int       `json:"active_sessions"`
	ActiveP2PSessions int       `json:"active_p2p_sessions,omitempty"`
	ActiveWebSessions int       `json:"active_web_sessions,omitempty"`
	P2PMode           string    `json:"p2p_mode,omitempty"`
	P2PNATType        string    `json:"p2p_nat_type,omitempty"`
	P2PSTUNServer     string    `json:"p2p_stun_server,omitempty"`
	DevicesCount      int       `json:"devices_count"`
	PairingActive   bool      `json:"pairing_active"`
	PassportSub     string    `json:"passport_sub,omitempty"`
	PassportTier    string    `json:"passport_tier,omitempty"`
	PassportExp     int64     `json:"passport_exp,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	LastErrorCode   string    `json:"last_error_code,omitempty"`
	LastConnectedAt time.Time `json:"last_connected_at,omitempty"`
}

// PairStartResult is returned to CLI/Admin when creating an active pairing window.
type PairStartResult struct {
	PairURI   string    `json:"pair_uri"`
	RelayURL  string    `json:"relay_url"`
	NodeID    string    `json:"node_id"`
	PCFP      string    `json:"pc_fp"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
	PCName    string    `json:"pc_name"`
}

// PairStatusResult reports the current status of the active pairing session.
type PairStatusResult struct {
	Active       bool              `json:"active"`
	Consumed     bool              `json:"consumed"`
	Locked       bool              `json:"locked"`
	Expired      bool              `json:"expired"`
	Attempts     int               `json:"attempts"`
	ExpiresAt    time.Time         `json:"expires_at,omitempty"`
	PairedDevice *AuthorizedDevice `json:"paired_device,omitempty"`
}

// RelayManager manages the PC-side Relay control WSS, incoming data mTLS/yamux sessions,
// pairing state machine, and device authorization/revocation with zero TOCTOU.
type RelayManager struct {
	id              *relayproto.Identity
	chanLn          *chanListener
	outerTLS        *tls.Config  // optional override for tests (e.g. self-signed test relay CA)
	outerHTTPClient *http.Client // reusable client when outerTLS != nil (avoids Transport leaks)
	authHTTPClient  *http.Client // optional override for auth.ifly.qzz.io calls in tests
	nowFn           func() time.Time
	dialSem         chan struct{}
	pcName          string
	maxTotal        int
	maxPerDev       int
	maxPairCon      int
	maxWebTotal     int
	p2pMaxTotal            int
	p2pMaxInFlight         int
	p2pCooldown            time.Duration
	p2pPunchTimeout        time.Duration
	p2pBindIP              string
	p2pListenUDPFn         func() (*net.UDPConn, netip.Addr, error)
	p2pLocalCandsFn        func(port int) []p2p.Candidate
	p2pFilterTgtFn         func(cands []p2p.Candidate) []p2p.PunchTarget
	p2pSTUNServersOverride []string
	p2pSTUNOpts            *p2p.STUNRaceOptions

	// authMu guards device whitelist, activeSessions, P2P sessions/attempts, pairing, and stopped state (prevents revoke/stop TOCTOU).
	authMu            sync.Mutex
	fedMgr            *FedManager // Physically isolated cross-host federation manager (zero sharing of chanLn/devices)
	onlineCacheMu     sync.Mutex
	onlineCacheAt     time.Time
	onlineCacheNodes  map[string]bool
	stopped           bool
	sessionEpoch      uint64
	devices           map[string]*AuthorizedDevice // keyed by DeviceFP
	activeSessions    map[string]map[*activeRelaySession]struct{}
	activeTotal       int
	webSessions       map[string]*WebSession // keyed by WebSessionID
	webSessionsByGWFP map[string]string      // GatewayFP -> WebSessionID
	activeWebSessions map[string]map[*activeWebSession]struct{}
	activeWebTotal    int // Strictly decoupled from activeTotal (never blocks pendingControlRefresh or mobile quota)
	activeP2PSessions map[string]*activeP2PSession   // keyed by DeviceFP (max 1 per device, decoupled from Relay maxPerDev)
	inFlightP2P       map[string]*inFlightP2PAttempt // keyed by attemptID
	p2pLastNegotiate  map[string]time.Time           // keyed by DeviceFP
	p2pModeOverride   p2p.Mode
	p2pLastNATType    string
	p2pLastSTUNServer string
	pairSession       *activePairing
	pairActive        int
	pairActiveFPs     map[string]bool

	// Lifecycle & status mutex
	runMu                 sync.Mutex
	cfg                   RelayConfig
	runCtx                context.Context
	runCancel             context.CancelFunc
	controlCancel         context.CancelFunc
	controlEpoch          uint64
	smoothRefreshFlag     bool
	pendingControlRefresh bool
	autoRenewBackoffUntil time.Time
	lastDirSyncAt         time.Time
	connected             bool
	lastError             string
	lastErrorCode         string
	terminalErr           error
	lastConnectedAt       time.Time
	regCh                 chan struct{}
	attemptDoneCh         chan struct{}
	stopWg                sync.WaitGroup
}

func NewRelayManager(id *relayproto.Identity, outerTLS *tls.Config) (*RelayManager, error) {
	if id == nil {
		var err error
		id, err = loadOrCreatePCIdentity()
		if err != nil {
			return nil, err
		}
	}
	var devs map[string]*AuthorizedDevice
	var webSess map[string]*WebSession
	err := withRelayStoreLock(func() error {
		var lerr error
		devs, lerr = loadAuthorizedDevicesMapLocked()
		if lerr != nil {
			return lerr
		}
		webSess, lerr = loadWebSessionsMapLocked()
		return lerr
	})
	if err != nil {
		return nil, err
	}
	webByFP := make(map[string]string, len(webSess))
	for sid, ws := range webSess {
		if ws != nil && !ws.Revoked && relayproto.IsLowerHex(ws.GatewayFP, 64) {
			webByFP[ws.GatewayFP] = sid
		}
	}
	host, _ := os.Hostname()
	host = relayproto.SanitizeMetadata(host, 64)
	if host == "" {
		host = "iFlyTerm-PC"
	}
	// Always build a dedicated HTTP client with redirects disabled so custom auth
	// headers (X-TT-Cert / X-TT-Sig / X-TT-Node) can never leak across redirects
	// or downgrade from wss:// to ws://.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if outerTLS != nil {
		tr.TLSClientConfig = outerTLS.Clone()
	}
	outerClient := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &RelayManager{
		id:              id,
		chanLn:          newChanListener(64),
		outerTLS:        outerTLS,
		outerHTTPClient: outerClient,
		dialSem:         make(chan struct{}, 8),
		pcName:          host,
		maxTotal:          16,
		maxPerDev:         2,
		maxPairCon:        4,
		maxWebTotal:       defaultMaxWebTotal,
		p2pMaxTotal:       defaultP2PMaxTotal,
		p2pMaxInFlight:    defaultP2PMaxInFlight,
		p2pCooldown:       defaultP2PCooldown,
		p2pPunchTimeout:   defaultP2PPunchTimeout,
		devices:           devs,
		activeSessions:    make(map[string]map[*activeRelaySession]struct{}),
		webSessions:       webSess,
		webSessionsByGWFP: webByFP,
		activeWebSessions: make(map[string]map[*activeWebSession]struct{}),
		activeP2PSessions: make(map[string]*activeP2PSession),
		inFlightP2P:       make(map[string]*inFlightP2PAttempt),
		p2pLastNegotiate:  make(map[string]time.Time),
		pairActiveFPs:     make(map[string]bool),
		regCh:             make(chan struct{}),
		attemptDoneCh:     make(chan struct{}),
		nowFn:             time.Now,
	}, nil
}

func (m *RelayManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *RelayManager) authClient(cfg RelayConfig) *RelayAuthClient {
	cli := newRelayAuthClient(cfg.EffectiveAuthURL(), m.authHTTPClient)
	cli.NowFn = m.now
	return cli
}

// OnlineNodesSnapshot returns a short-TTL (5s) cached set of online peer node_ids from Relay bindings
// so GET /api/fed/hosts accurately reports reachable="online" with transport="idle" after 25s idle reap (P1-3, R1).
func (m *RelayManager) OnlineNodesSnapshot() map[string]bool {
	if m == nil {
		return nil
	}
	now := m.now()
	m.onlineCacheMu.Lock()
	if m.onlineCacheNodes != nil && now.Sub(m.onlineCacheAt) < 5*time.Second {
		cp := make(map[string]bool, len(m.onlineCacheNodes))
		for k, v := range m.onlineCacheNodes {
			cp[k] = v
		}
		m.onlineCacheMu.Unlock()
		return cp
	}
	m.onlineCacheMu.Unlock()

	m.runMu.Lock()
	cfg := m.cfg
	connected := m.connected
	m.runMu.Unlock()
	relayURL := strings.TrimSpace(cfg.EffectiveRelayURL())
	if !cfg.Enabled || !connected || relayURL == "" || strings.TrimSpace(cfg.RelayToken) == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := RelayListBindings(ctx, relayURL, cfg.RelayToken, m.outerTLS)
	if err != nil || resp == nil {
		return nil
	}
	nodes := make(map[string]bool, len(resp.Bindings)+len(resp.LegacyNodes))
	for _, b := range resp.Bindings {
		if b.Online && strings.TrimSpace(b.NodeID) != "" {
			nodes[strings.TrimSpace(b.NodeID)] = true
		}
	}
	for _, b := range resp.LegacyNodes {
		if b.Online && strings.TrimSpace(b.NodeID) != "" {
			nodes[strings.TrimSpace(b.NodeID)] = true
		}
	}
	m.onlineCacheMu.Lock()
	m.onlineCacheAt = m.now()
	m.onlineCacheNodes = nodes
	m.onlineCacheMu.Unlock()

	cp := make(map[string]bool, len(nodes))
	for k, v := range nodes {
		cp[k] = v
	}
	return cp
}

func (m *RelayManager) signalAttemptDoneLocked() {
	if m.attemptDoneCh != nil {
		select {
		case <-m.attemptDoneCh:
		default:
			close(m.attemptDoneCh)
		}
	}
}

func (m *RelayManager) triggerSmoothControlRefresh() {
	m.runMu.Lock()
	m.pendingControlRefresh = false
	m.smoothRefreshFlag = true
	cc := m.controlCancel
	m.runMu.Unlock()
	if cc != nil {
		cc()
	}
}

// Listener returns the net.Listener feeding verified Relay yamux streams into http.Server.
func (m *RelayManager) Listener() net.Listener {
	return m.chanLn
}

// Identity returns PC's Ed25519 identity.
func (m *RelayManager) Identity() *relayproto.Identity {
	return m.id
}

// SetFedManager wires the physically isolated FedManager for ALPNFedMux / ALPNFedPair dispatch.
func (m *RelayManager) SetFedManager(fm *FedManager) {
	m.authMu.Lock()
	m.fedMgr = fm
	m.authMu.Unlock()
}

func (m *RelayManager) getFedManager() *FedManager {
	m.authMu.Lock()
	fm := m.fedMgr
	m.authMu.Unlock()
	return fm
}

// IsDeviceAuthorized checks under authMu whether deviceFP is currently authorized and not revoked.
func (m *RelayManager) IsDeviceAuthorized(deviceFP string) bool {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return m.isAuthorizedLocked(deviceFP) != nil
}

func (m *RelayManager) isAuthorizedLocked(deviceFP string) *AuthorizedDevice {
	d := m.devices[deviceFP]
	if d == nil || d.Revoked {
		return nil
	}
	return d
}

// StartOrReload dynamically starts or restarts the Relay control loop with new config.
func (m *RelayManager) StartOrReload(cfg RelayConfig) {
	m.StartOrReloadWithRebind(cfg, false)
}

// StartOrReloadWithRebind starts or restarts Relay; when rebindOnce is true, the first
// registration attempt sets RegVer=2, Rebind=true (never persisted to disk).
func (m *RelayManager) StartOrReloadWithRebind(cfg RelayConfig, rebindOnce bool) {
	m.runMu.Lock()
	prevURL := strings.TrimSpace(m.cfg.RelayURL)
	prevSub := passportSubFromToken(m.cfg.RelayToken)
	nextURL := strings.TrimSpace(cfg.RelayURL)
	nextSub := passportSubFromToken(cfg.RelayToken)
	needCloseSessions := !cfg.Enabled || nextURL == "" ||
		(prevURL != "" && prevURL != nextURL) ||
		prevSub != nextSub

	if m.runCancel != nil {
		m.runCancel()
		m.runCancel = nil
	}
	m.controlEpoch++
	m.controlCancel = nil
	m.cfg = cfg
	m.connected = false
	m.lastError = ""
	m.lastErrorCode = ""
	m.terminalErr = nil
	m.smoothRefreshFlag = false
	m.pendingControlRefresh = false
	m.autoRenewBackoffUntil = time.Time{}
	m.regCh = make(chan struct{})
	m.attemptDoneCh = make(chan struct{})
	if !cfg.Enabled || nextURL == "" {
		m.signalAttemptDoneLocked()
		m.runMu.Unlock()
		m.authMu.Lock()
		m.stopped = true
		m.sessionEpoch++
		m.authMu.Unlock()
		m.closeAllActiveSessions()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.runCtx = ctx
	m.runCancel = cancel
	m.stopWg.Add(1)
	hasPassport := relayproto.IsPassportToken(cfg.RelayToken)
	if hasPassport {
		m.stopWg.Add(1)
	}
	m.runMu.Unlock()

	m.authMu.Lock()
	m.stopped = false
	if needCloseSessions {
		m.sessionEpoch++
	}
	m.authMu.Unlock()
	if needCloseSessions {
		m.closeAllActiveSessions()
		if fm := m.getFedManager(); fm != nil {
			fm.CloseAllOnRelaySwitch()
		}
	}

	go func() {
		defer m.stopWg.Done()
		m.controlLoop(ctx, rebindOnce)
	}()
	if hasPassport {
		go func() {
			defer m.stopWg.Done()
			m.autoRenewLoop(ctx)
		}()
	}
}

// WaitRegistered waits up to timeout for the control WSS to reach registered state,
// waking up immediately on terminal errors (4009 host_limit_reached, 4010 unbound, 4011 token_expired).
func (m *RelayManager) WaitRegistered(timeout time.Duration) error {
	m.runMu.Lock()
	if m.connected {
		m.runMu.Unlock()
		return nil
	}
	if m.terminalErr != nil {
		err := m.terminalErr
		m.runMu.Unlock()
		return err
	}
	regCh := m.regCh
	doneCh := m.attemptDoneCh
	m.runMu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-regCh:
		return nil
	case <-doneCh:
		m.runMu.Lock()
		defer m.runMu.Unlock()
		if m.connected {
			return nil
		}
		if m.terminalErr != nil {
			return m.terminalErr
		}
		if m.lastError != "" {
			return fmt.Errorf("relay not connected: %s", m.lastError)
		}
		return errors.New("relay registration aborted")
	case <-timer.C:
		m.runMu.Lock()
		if m.connected {
			m.runMu.Unlock()
			return nil
		}
		if m.terminalErr != nil {
			err := m.terminalErr
			m.runMu.Unlock()
			return err
		}
		lastErr := m.lastError
		m.runMu.Unlock()
		if lastErr != "" {
			return fmt.Errorf("relay not connected: %s", lastErr)
		}
		return errors.New("timeout waiting for relay registration")
	}
}

// Stop gracefully shuts down the control loop, active sessions, and chanListener.
func (m *RelayManager) Stop() {
	m.runMu.Lock()
	if m.runCancel != nil {
		m.runCancel()
		m.runCancel = nil
	}
	m.connected = false
	m.runMu.Unlock()

	m.authMu.Lock()
	m.stopped = true
	m.authMu.Unlock()

	m.closeAllActiveSessions()
	if fm := m.getFedManager(); fm != nil {
		fm.CloseAllOnRelaySwitch()
	}
	_ = m.chanLn.Close()
	m.stopWg.Wait()
	if m.outerHTTPClient != nil {
		m.outerHTTPClient.CloseIdleConnections()
	}
}

func (m *RelayManager) closeAllActiveSessions() {
	m.authMu.Lock()
	var toClose []*activeRelaySession
	for fp, set := range m.activeSessions {
		for s := range set {
			toClose = append(toClose, s)
		}
		delete(m.activeSessions, fp)
	}
	m.activeTotal = 0

	var webToClose []*activeWebSession
	for sid, set := range m.activeWebSessions {
		for ws := range set {
			webToClose = append(webToClose, ws)
		}
		delete(m.activeWebSessions, sid)
	}
	m.activeWebTotal = 0

	var p2pSessions []*activeP2PSession
	for fp, ps := range m.activeP2PSessions {
		p2pSessions = append(p2pSessions, ps)
		delete(m.activeP2PSessions, fp)
	}
	var p2pAttempts []*inFlightP2PAttempt
	for id, att := range m.inFlightP2P {
		att.aborted = true
		p2pAttempts = append(p2pAttempts, att)
		delete(m.inFlightP2P, id)
	}
	m.p2pLastNATType = ""
	m.p2pLastSTUNServer = ""
	m.authMu.Unlock()

	for _, s := range toClose {
		s.closeAll()
	}
	for _, ws := range webToClose {
		ws.closeAll()
	}
	for _, att := range p2pAttempts {
		att.abortAndWait()
	}
	for _, ps := range p2pSessions {
		ps.closeAll("relay manager stopped")
	}
}

func (m *RelayManager) Status() RelayStatusSnapshot {
	m.runMu.Lock()
	snap := RelayStatusSnapshot{
		Enabled:         m.cfg.Enabled,
		Connected:       m.connected,
		RelayURL:        m.cfg.RelayURL,
		NodeID:          m.id.NodeID,
		PCFP:            m.id.SPKIFP,
		LastError:       m.lastError,
		LastErrorCode:   m.lastErrorCode,
		LastConnectedAt: m.lastConnectedAt,
	}
	tok := m.cfg.RelayToken
	m.runMu.Unlock()

	if relayproto.IsPassportToken(tok) {
		if fp, err := relayproto.ParseFullPassport(tok); err == nil {
			snap.PassportSub = fp.Payload.Sub
			snap.PassportTier = fp.Payload.Tier
			snap.PassportExp = fp.Payload.EXP
		}
	}

	snap.P2PMode = string(m.effectiveP2PMode())

	m.authMu.Lock()
	snap.ActiveSessions = m.activeTotal
	snap.ActiveP2PSessions = len(m.activeP2PSessions)
	snap.ActiveWebSessions = m.activeWebTotal
	if snap.P2PMode != string(p2p.ModeOff) {
		snap.P2PNATType = m.p2pLastNATType
		snap.P2PSTUNServer = m.p2pLastSTUNServer
	}
	snap.DevicesCount = len(m.devices)
	if m.pairSession != nil && !m.pairSession.consumed && !m.pairSession.locked && time.Now().Before(m.pairSession.expiresAt) {
		snap.PairingActive = true
	}
	m.authMu.Unlock()
	return snap
}

func (m *RelayManager) ListDevices() []*AuthorizedDevice {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	out := make([]*AuthorizedDevice, 0, len(m.devices))
	for _, d := range m.devices {
		cp := *d
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].PairedAt.Before(out[j].PairedAt)
	})
	return out
}

// StartPairing atomically creates/replaces a short-lived 128-bit pairing session and returns the URI.
func (m *RelayManager) StartPairing(ttl time.Duration) (PairStartResult, error) {
	if ttl <= 0 || ttl > 30*time.Minute {
		ttl = 5 * time.Minute
	}
	m.runMu.Lock()
	cfg := m.cfg
	m.runMu.Unlock()
	if !cfg.Enabled || strings.TrimSpace(cfg.RelayURL) == "" {
		return PairStartResult{}, errors.New("relay not configured; pass --relay-url first")
	}

	code, err := relayproto.RandomHex(16) // 128-bit CSPRNG
	if err != nil {
		return PairStartResult{}, err
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)

	q := url.Values{}
	q.Set("v", "1")
	q.Set("mode", "relay")
	q.Set("relay", cfg.RelayURL)
	q.Set("node", m.id.NodeID)
	q.Set("fp", m.id.SPKIFP)
	q.Set("code", code)
	if relayproto.IsPassportToken(cfg.RelayToken) {
		if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
			return PairStartResult{}, err
		}
		ptCtx, ptCancel := context.WithTimeout(context.Background(), 6*time.Second)
		ptResp, pterr := m.authClient(cfg).RequestPairTicket(ptCtx, cfg.RelayToken, m.id.NodeID)
		ptCancel()
		if pterr != nil {
			return PairStartResult{}, fmt.Errorf("申请配对入场票据失败: %w", pterr)
		}
		if ptResp == nil {
			return PairStartResult{}, errors.New("申请配对入场票据失败: 空响应")
		}
		ptParsed, perr := relayproto.ParseFullPassport(ptResp.PairTicket)
		if perr != nil || ptParsed.Payload.Scope != relayproto.ScopePairOnly || !strings.EqualFold(ptParsed.Payload.BindNode, m.id.NodeID) || m.now().Unix() >= ptParsed.Payload.EXP {
			return PairStartResult{}, errors.New("服务端返回的配对入场票据无效或已过期")
		}
		q.Set("pt", ptResp.PairTicket)
	} else if cfg.RelayToken != "" {
		q.Set("rt", cfg.RelayToken)
	}
	if m.pcName != "" {
		q.Set("name", m.pcName)
	}

	ps := &activePairing{
		code:        code,
		createdAt:   now,
		expiresAt:   exp,
		maxAttempts: 5,
		doneCh:      make(chan struct{}),
	}

	m.authMu.Lock()
	if m.pairSession != nil {
		m.pairSession.finish()
	}
	m.pairSession = ps
	m.authMu.Unlock()

	uri := "iflyterm://pair?" + q.Encode()
	return PairStartResult{
		PairURI:   uri,
		RelayURL:  cfg.RelayURL,
		NodeID:    m.id.NodeID,
		PCFP:      m.id.SPKIFP,
		Code:      code,
		ExpiresAt: exp,
		PCName:    m.pcName,
	}, nil
}

func (m *RelayManager) PairStatus() PairStatusResult {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	ps := m.pairSession
	if ps == nil {
		return PairStatusResult{}
	}
	expired := time.Now().After(ps.expiresAt)
	active := !ps.consumed && !ps.locked && !expired
	res := PairStatusResult{
		Active:    active,
		Consumed:  ps.consumed,
		Locked:    ps.locked,
		Expired:   expired,
		Attempts:  ps.attempts,
		ExpiresAt: ps.expiresAt,
	}
	if ps.pairedDev != nil {
		cp := *ps.pairedDev
		res.PairedDevice = &cp
	}
	return res
}

// RevokeDevice marks device revoked in memory + disk and IMMEDIATELY terminates all active sessions for its DeviceFP.
func (m *RelayManager) RevokeDevice(idOrFP string) (*AuthorizedDevice, error) {
	q := strings.ToLower(strings.TrimSpace(idOrFP))
	if q == "" {
		return nil, errors.New("empty device id")
	}

	var target *AuthorizedDevice
	var toClose []*activeRelaySession
	var webToClose []*activeWebSession
	var p2pToClose *activeP2PSession
	var p2pAttempts []*inFlightP2PAttempt

	m.authMu.Lock()
	now := m.now().UTC()
	for _, d := range m.devices {
		if strings.EqualFold(d.DeviceID, q) || d.DeviceFP == q || (len(q) >= 8 && strings.HasPrefix(d.DeviceFP, q)) {
			d.Revoked = true
			d.RevokedAt = now
			cp := *d
			target = &cp
			break
		}
	}
	if target == nil {
		m.authMu.Unlock()
		return nil, fmt.Errorf("device not found: %s", idOrFP)
	}

	// Cascade-revoke all WebSessions issued by this mobile device inside authMu.
	webChanged := false
	var revokedWebIDs []string
	for sid, ws := range m.webSessions {
		if ws != nil && ws.IssuedByDeviceFP == target.DeviceFP && !ws.Revoked {
			ws.Revoked = true
			ws.RevokedAt = now
			if m.webSessionsByGWFP[ws.GatewayFP] == sid {
				delete(m.webSessionsByGWFP, ws.GatewayFP)
			}
			revokedWebIDs = append(revokedWebIDs, sid)
			webChanged = true
		}
	}

	// Persist under unified OS lock while holding authMu (single-writer guarantee).
	saveErr := withRelayStoreLock(func() error {
		if err := saveAuthorizedDevicesMapLocked(m.devices); err != nil {
			return err
		}
		if webChanged {
			return saveWebSessionsMapLocked(m.webSessions)
		}
		return nil
	})
	if saveErr != nil {
		m.authMu.Unlock()
		return nil, saveErr
	}

	// Detach every active session (Relay + Web + P2P + in-flight P2P punch) for this device_fp inside authMu (eliminates TOCTOU).
	if set := m.activeSessions[target.DeviceFP]; len(set) > 0 {
		for s := range set {
			toClose = append(toClose, s)
		}
		m.activeTotal -= len(set)
		if m.activeTotal < 0 {
			m.activeTotal = 0
		}
		delete(m.activeSessions, target.DeviceFP)
	}
	for _, sid := range revokedWebIDs {
		if set := m.activeWebSessions[sid]; len(set) > 0 {
			for aws := range set {
				webToClose = append(webToClose, aws)
			}
			m.activeWebTotal -= len(set)
			if m.activeWebTotal < 0 {
				m.activeWebTotal = 0
			}
			delete(m.activeWebSessions, sid)
		}
	}
	if ps := m.activeP2PSessions[target.DeviceFP]; ps != nil {
		p2pToClose = ps
		delete(m.activeP2PSessions, target.DeviceFP)
	}
	for id, att := range m.inFlightP2P {
		if att.deviceFP == target.DeviceFP {
			att.aborted = true
			p2pAttempts = append(p2pAttempts, att)
			delete(m.inFlightP2P, id)
		}
	}
	m.authMu.Unlock()

	for _, s := range toClose {
		s.closeAll()
	}
	for _, aws := range webToClose {
		aws.closeAll()
	}
	for _, att := range p2pAttempts {
		att.abortAndWait()
	}
	if p2pToClose != nil {
		p2pToClose.closeAll("device revoked")
	}
	return target, nil
}

func (m *RelayManager) dialOptions(hdr http.Header) *websocket.DialOptions {
	httpCli := m.outerHTTPClient
	if httpCli == nil {
		httpCli = &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &websocket.DialOptions{
		HTTPHeader:      hdr,
		HTTPClient:      httpCli,
		CompressionMode: websocket.CompressionDisabled,
	}
}

func (m *RelayManager) controlLoop(ctx context.Context, rebindOnce bool) {
	backoff := time.Second
	wantRebind := rebindOnce
	for {
		if ctx.Err() != nil {
			return
		}
		startedAt := time.Now().Round(0)
		connectedOnce, replaced, wokeFromSleep, err := m.runControlOnce(ctx, wantRebind)
		if connectedOnce {
			wantRebind = false
		}
		if ctx.Err() != nil {
			return
		}

		// Terminal error (4009 host_limit_reached / 4010 unbound / 4011 token_expired): stop reconnecting and wake WaitRegistered immediately.
		var rce *RelayConnectError
		if errors.As(err, &rce) && isTerminalRelayCode(rce.Code) {
			m.runMu.Lock()
			if ctx.Err() == nil {
				m.connected = false
				m.terminalErr = rce
				m.lastErrorCode = rce.Code
				m.lastError = relayproto.RedactSecrets(rce.Error())
				m.signalAttemptDoneLocked()
			}
			m.runMu.Unlock()
			return
		}

		m.runMu.Lock()
		if ctx.Err() == nil {
			m.connected = false
			if err != nil {
				m.lastError = relayproto.RedactSecrets(err.Error())
			}
			select {
			case <-m.regCh:
				m.regCh = make(chan struct{})
			default:
			}
		}
		m.runMu.Unlock()

		if wokeFromSleep && !replaced {
			// Immediate 0-backoff reconnect after Windows sleep/resume probe failure or smooth passport refresh.
			backoff = time.Second
			continue
		}

		if replaced {
			// Anti-kick-storm backoff on Close 4001 replaced
			fmt.Fprintf(os.Stderr, "[relay] WARNING: control connection replaced (4001) - check for duplicate PC identity!\n")
			backoff = 10*time.Second + time.Duration(rand.Int64N(int64(20*time.Second)))
		} else if time.Now().Round(0).Sub(startedAt) > 60*time.Second {
			backoff = time.Second
		} else {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
		// Add ±25% jitter
		jitter := time.Duration(float64(backoff) * (0.75 + rand.Float64()*0.5))
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter):
		}
	}
}

func (m *RelayManager) autoRenewLoop(ctx context.Context) {
	firstTimer := time.NewTimer(30 * time.Second)
	defer firstTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-firstTimer.C:
	}
	m.trySyncDirectoryOnce(ctx)
	m.tryAutoRenewOnce(ctx)

	tk := time.NewTicker(30 * time.Minute)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			m.trySyncDirectoryOnce(ctx)
			m.tryAutoRenewOnce(ctx)
		}
	}
}

func (m *RelayManager) trySyncDirectoryOnce(ctx context.Context) {
	now := m.now()
	m.runMu.Lock()
	cfg := m.cfg
	lastSync := m.lastDirSyncAt
	m.runMu.Unlock()
	if !lastSync.IsZero() && now.Sub(lastSync) < 6*time.Hour {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	_, err := m.authClient(cfg).SyncDirectory(syncCtx)
	cancel()
	if err == nil {
		m.runMu.Lock()
		m.lastDirSyncAt = now
		m.runMu.Unlock()
	}
}

func (m *RelayManager) tryAutoRenewOnce(ctx context.Context) {
	now := m.now()
	m.runMu.Lock()
	cfg := m.cfg
	backoffUntil := m.autoRenewBackoffUntil
	m.runMu.Unlock()

	if !backoffUntil.IsZero() && now.Before(backoffUntil) {
		return
	}
	if !relayproto.IsPassportToken(cfg.RelayToken) {
		return
	}
	fp, err := relayproto.ParseFullPassport(cfg.RelayToken)
	if err != nil {
		return
	}
	if !ShouldAutoRenew(fp, m.id.NodeID, now) {
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	resp, rerr := m.authClient(cfg).AutoRenewPassport(reqCtx, cfg.RelayToken)
	cancel()
	if rerr != nil {
		var apiErr *AuthAPIError
		nextBackoff := 6 * time.Hour
		if errors.As(rerr, &apiErr) {
			switch apiErr.Code {
			case "star_required", "fixed_term":
				nextBackoff = 7 * 24 * time.Hour
			case "renew_cooldown", "already_renewed":
				nextBackoff = 24 * time.Hour
			}
		}
		m.runMu.Lock()
		if ctx.Err() == nil && m.cfg.RelayToken == cfg.RelayToken {
			m.autoRenewBackoffUntil = now.Add(nextBackoff)
		}
		m.runMu.Unlock()
		return
	}
	if resp == nil || !relayproto.IsPassportToken(resp.Passport) {
		m.runMu.Lock()
		if ctx.Err() == nil && m.cfg.RelayToken == cfg.RelayToken {
			m.autoRenewBackoffUntil = now.Add(6 * time.Hour)
		}
		m.runMu.Unlock()
		return
	}
	newFP, perr := relayproto.ParseFullPassport(resp.Passport)
	if perr != nil ||
		newFP.Payload.Scope != relayproto.ScopeFull ||
		newFP.Payload.Sub != fp.Payload.Sub ||
		newFP.Payload.EXP <= now.Unix() ||
		newFP.Payload.EXP <= fp.Payload.EXP ||
		newFP.Payload.JTI == fp.Payload.JTI ||
		verifyPassportIssuerIfDirAvailable(resp.Passport) != nil {
		m.runMu.Lock()
		if ctx.Err() == nil && m.cfg.RelayToken == cfg.RelayToken {
			m.autoRenewBackoffUntil = now.Add(6 * time.Hour)
		}
		m.runMu.Unlock()
		return
	}

	// Atomically CAS-persist refreshed passport to disk under a single OS lock before hot-updating in memory.
	// If the disk config has already switched to another token/account, abort silently without overwriting.
	if ctx.Err() != nil {
		return
	}
	updatedOnDisk, serr := casUpdateRelayToken(cfg.RelayToken, resp.Passport)
	if serr != nil || !updatedOnDisk {
		return
	}

	m.runMu.Lock()
	// Guard against concurrent StartOrReload replacing config with a different account.
	if ctx.Err() != nil || m.cfg.RelayToken != cfg.RelayToken {
		m.runMu.Unlock()
		return
	}
	m.cfg.RelayToken = resp.Passport
	m.autoRenewBackoffUntil = time.Time{}
	m.runMu.Unlock()

	// Smooth control-plane refresh: reconnect immediately if idle (or < 24h left on old cert);
	// otherwise defer until activeTotal drops to 0, re-checking activeTotal after setting flag to prevent lost wakeup.
	m.authMu.Lock()
	active := m.activeTotal
	m.authMu.Unlock()
	oldRem := time.Duration(fp.Payload.EXP-now.Unix()) * time.Second
	if active == 0 || oldRem < 24*time.Hour {
		m.triggerSmoothControlRefresh()
	} else {
		m.runMu.Lock()
		m.pendingControlRefresh = true
		m.runMu.Unlock()

		m.authMu.Lock()
		stillActive := m.activeTotal
		m.authMu.Unlock()
		if stillActive == 0 {
			m.triggerSmoothControlRefresh()
		}
	}
}

func (m *RelayManager) checkAutoRenewedReplacement(connJTI string) bool {
	if connJTI == "" {
		return false
	}
	m.runMu.Lock()
	latestTok := m.cfg.RelayToken
	m.runMu.Unlock()
	if !relayproto.IsPassportToken(latestTok) {
		return false
	}
	lfp, lerr := relayproto.ParseFullPassport(latestTok)
	return lerr == nil && lfp.Payload.JTI != connJTI && m.now().Unix() < lfp.Payload.EXP
}

func (m *RelayManager) runControlOnce(ctx context.Context, rebindOnce bool) (connectedOnce bool, replaced bool, wokeFromSleep bool, err error) {
	m.runMu.Lock()
	cfg := m.cfg
	m.smoothRefreshFlag = false
	m.runMu.Unlock()

	var connJTI string
	if relayproto.IsPassportToken(cfg.RelayToken) {
		if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
			return false, false, false, &RelayConnectError{Code: "invalid_relay_url", Message: err.Error()}
		}
		fp, perr := relayproto.ParseFullPassport(cfg.RelayToken)
		if perr != nil {
			return false, false, false, &RelayConnectError{Code: "token_expired", Message: "本地通行证格式损坏，请重新登录"}
		}
		if m.now().Unix() >= fp.Payload.EXP {
			return false, false, false, &RelayConnectError{Code: "token_expired", Message: "中转通行证已过期，请执行 iflyterm relay login 或 iflyterm relay refresh 续期"}
		}
		connJTI = fp.Payload.JTI
	}

	wsURL, urlPath, err := relayproto.BuildRelayWSURL(cfg.RelayURL, relayproto.PathPC, "")
	if err != nil {
		return false, false, false, err
	}
	canonHost, err := relayproto.CanonicalHostFromURL(wsURL)
	if err != nil {
		return false, false, false, err
	}
	hdr := make(http.Header)
	if err := relayproto.SignEdgeHeaders(hdr, cfg.RelayToken, canonHost, http.MethodGet, urlPath, m.id.NodeID, "", m.now()); err != nil {
		return false, false, false, err
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	ws, _, err := websocket.Dial(dialCtx, wsURL, m.dialOptions(hdr))
	dialCancel()
	if err != nil {
		return false, false, false, err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(relayproto.MaxControlReadLimit)

	// 1. Challenge-response Ed25519 domain-bound registration (RegVer=2 with rebind + host_label)
	regCtx, regCancel := context.WithTimeout(ctx, 8*time.Second)
	_, raw, err := ws.Read(regCtx)
	if err != nil {
		regCancel()
		if rce := mapCloseStatusToConnectErr(websocket.CloseStatus(err), nil); rce != nil {
			if (rce.Code == "token_expired" || rce.Code == "revoked") && m.checkAutoRenewedReplacement(connJTI) {
				return false, false, true, nil
			}
			return false, false, false, rce
		}
		return false, false, false, fmt.Errorf("read challenge: %w", err)
	}
	var chal relayproto.ControlMsg
	if err := json.Unmarshal(raw, &chal); err != nil || chal.Type != "challenge" {
		regCancel()
		return false, false, false, errors.New("unexpected challenge frame")
	}
	if !relayproto.IsLowerHex(chal.Nonce, 64) {
		regCancel()
		return false, false, false, errors.New("invalid challenge nonce format")
	}
	skew := m.now().Unix() - chal.ServerTS
	if skew < -300 || skew > 300 {
		regCancel()
		return false, false, false, fmt.Errorf("relay clock skew too large: %ds", skew)
	}
	regMsg := relayproto.BuildRegSignMessageV2(canonHost, m.id.NodeID, chal.Nonce, chal.ServerTS, rebindOnce)
	sig := ed25519.Sign(m.id.PrivateKey, regMsg)
	regBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "register",
		NodeID:    m.id.NodeID,
		PubKey:    base64.StdEncoding.EncodeToString(m.id.PublicKey),
		Sig:       base64.StdEncoding.EncodeToString(sig),
		RegVer:    2,
		Rebind:    rebindOnce,
		HostLabel: relayproto.SanitizeMetadata(m.pcName, 32),
	})
	if err := ws.Write(regCtx, websocket.MessageText, regBytes); err != nil {
		regCancel()
		if rce := mapCloseStatusToConnectErr(websocket.CloseStatus(err), nil); rce != nil {
			if (rce.Code == "token_expired" || rce.Code == "revoked") && m.checkAutoRenewedReplacement(connJTI) {
				return false, false, true, nil
			}
			return false, false, false, rce
		}
		return false, false, false, fmt.Errorf("write register: %w", err)
	}
	_, raw2, err := ws.Read(regCtx)
	regCancel()
	if err != nil {
		if rce := mapCloseStatusToConnectErr(websocket.CloseStatus(err), nil); rce != nil {
			if (rce.Code == "token_expired" || rce.Code == "revoked") && m.checkAutoRenewedReplacement(connJTI) {
				return false, false, true, nil
			}
			return false, false, false, rce
		}
		return false, false, false, fmt.Errorf("read registered: %w", err)
	}
	var regOK relayproto.ControlMsg
	if err := json.Unmarshal(raw2, &regOK); err != nil || regOK.Type != "registered" {
		if regOK.Type == "error" && regOK.Code != "" {
			if (regOK.Code == "token_expired" || regOK.Code == "revoked") && m.checkAutoRenewedReplacement(connJTI) {
				return false, false, true, nil
			}
			return false, false, false, &RelayConnectError{
				Code:       regOK.Code,
				Message:    regOK.Message,
				MaxHosts:   regOK.MaxHosts,
				BoundCount: regOK.BoundCount,
			}
		}
		return false, false, false, errors.New("relay registration rejected")
	}

	connCtx, connCancel := context.WithCancel(ctx)
	var myCtrlEpoch uint64
	defer func() {
		connCancel()
		m.runMu.Lock()
		if myCtrlEpoch != 0 && m.controlEpoch == myCtrlEpoch {
			m.controlCancel = nil
		}
		m.runMu.Unlock()
	}()

	m.runMu.Lock()
	if ctx.Err() != nil {
		m.runMu.Unlock()
		return true, false, false, ctx.Err()
	}
	m.controlEpoch++
	myCtrlEpoch = m.controlEpoch
	m.controlCancel = connCancel
	m.connected = true
	m.lastError = ""
	m.lastErrorCode = ""
	m.terminalErr = nil
	m.lastConnectedAt = time.Now().UTC()
	select {
	case <-m.regCh:
	default:
		close(m.regCh)
	}
	m.runMu.Unlock()

	// Heartbeat & Windows sleep/resume wall-clock detector (Round(0) strips monotonic clock!).
	pongCh := make(chan int64, 4)
	var wokeMu sync.Mutex
	wokeFlag := false
	go func() {
		prevWall := time.Now().Round(0)
		tk := time.NewTicker(25 * time.Second)
		defer tk.Stop()
		missed := 0
		for {
			select {
			case <-connCtx.Done():
				return
			case <-tk.C:
				nowWall := time.Now().Round(0)
				wallDelta := nowWall.Sub(prevWall)
				prevWall = nowWall
				if wallDelta > 45*time.Second {
					// System likely woke from Windows sleep; probe immediately and mark wokeFlag.
					wokeMu.Lock()
					wokeFlag = true
					wokeMu.Unlock()
					missed = 1
				}
				ts := time.Now().UnixMilli()
				pb, _ := json.Marshal(relayproto.ControlMsg{Type: "ping", TS: ts})
				wctx, wcancel := context.WithTimeout(connCtx, 5*time.Second)
				werr := ws.Write(wctx, websocket.MessageText, pb)
				wcancel()
				if werr != nil {
					connCancel()
					return
				}
				waitTimer := time.NewTimer(10 * time.Second)
				matched := false
			waitLoop:
				for {
					select {
					case gotTS := <-pongCh:
						if gotTS == ts {
							matched = true
							break waitLoop
						}
					case <-waitTimer.C:
						break waitLoop
					case <-connCtx.Done():
						waitTimer.Stop()
						return
					}
				}
				waitTimer.Stop()
				if matched {
					missed = 0
					wokeMu.Lock()
					wokeFlag = false
					wokeMu.Unlock()
				} else {
					missed++
					if missed >= 2 {
						connCancel()
						return
					}
				}
			}
		}
	}()

	var lastServerErr *relayproto.ControlMsg
	for {
		mtyp, data, rerr := ws.Read(connCtx)
		if rerr != nil {
			wokeMu.Lock()
			woke := wokeFlag
			wokeMu.Unlock()
			if ctx.Err() != nil {
				// Avoid blocking shutdown waiting for peer close frame on flaky links.
				_ = ws.CloseNow()
				return true, false, false, ctx.Err()
			}
			// Check smooth control-plane refresh triggered after background auto-renew
			m.runMu.Lock()
			wasSmooth := m.smoothRefreshFlag
			m.smoothRefreshFlag = false
			m.runMu.Unlock()
			if wasSmooth {
				_ = ws.Close(websocket.StatusNormalClosure, "refresh")
				return true, false, true, nil
			}
			closeCode := websocket.CloseStatus(rerr)
			if rce := mapCloseStatusToConnectErr(closeCode, lastServerErr); rce != nil {
				// Anti-false-stop guard on Close 4011 / revoked: if a newer valid passport already arrived, reconnect immediately!
				if (rce.Code == "token_expired" || rce.Code == "revoked") && m.checkAutoRenewedReplacement(connJTI) {
					return true, false, true, nil
				}
				return true, false, false, rce
			}
			return true, closeCode == relayproto.CloseReplaced, woke, rerr
		}
		if mtyp != websocket.MessageText {
			continue
		}
		var msg relayproto.ControlMsg
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "error":
			cp := msg
			lastServerErr = &cp
		case "pong":
			select {
			case pongCh <- msg.TS:
			default:
			}
		case "incoming":
			if !relayproto.IsLowerHex(msg.SessionID, 32) {
				continue
			}
			// Guard against malicious relay incoming flood via bounded semaphore (cap 8).
			// Semaphore is released as soon as dial + inner TLS 1.3 handshake finish (NOT held for yamux lifetime!).
			select {
			case m.dialSem <- struct{}{}:
				m.stopWg.Add(1)
				go func(sid string) {
					defer m.stopWg.Done()
					var relOnce sync.Once
					releaseSem := func() {
						relOnce.Do(func() { <-m.dialSem })
					}
					defer releaseSem()
					m.runMu.Lock()
					curCfg := m.cfg
					m.runMu.Unlock()
					m.handleIncomingSession(ctx, curCfg, sid, releaseSem)
				}(msg.SessionID)
			default:
			}
		}
	}
}

func mapCloseStatusToConnectErr(status websocket.StatusCode, lastErr *relayproto.ControlMsg) *RelayConnectError {
	if lastErr != nil && isTerminalRelayCode(lastErr.Code) {
		return &RelayConnectError{
			Code:       lastErr.Code,
			Message:    lastErr.Message,
			MaxHosts:   lastErr.MaxHosts,
			BoundCount: lastErr.BoundCount,
		}
	}
	switch status {
	case relayproto.CloseHostLimit:
		return &RelayConnectError{Code: "host_limit_reached"}
	case relayproto.CloseUnbound:
		return &RelayConnectError{Code: "unbound"}
	case relayproto.CloseTokenExpired:
		return &RelayConnectError{Code: "token_expired"}
	case websocket.StatusPolicyViolation:
		return &RelayConnectError{Code: "revoked"}
	default:
		return nil
	}
}

func (m *RelayManager) handleIncomingSession(parentCtx context.Context, cfg RelayConfig, sessionID string, releaseDialSem func()) {
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		return
	}
	m.authMu.Lock()
	expectedEpoch := m.sessionEpoch
	m.authMu.Unlock()
	wsURL, urlPath, err := relayproto.BuildRelayWSURL(cfg.RelayURL, relayproto.PathData, "session="+sessionID)
	if err != nil {
		return
	}
	canonHost, err := relayproto.CanonicalHostFromURL(wsURL)
	if err != nil {
		return
	}
	hdr := make(http.Header)
	if err := relayproto.SignEdgeHeaders(hdr, cfg.RelayToken, canonHost, http.MethodGet, urlPath, m.id.NodeID, "session="+sessionID, time.Now()); err != nil {
		return
	}

	// Hard 10s budget for outer dial + ready + inner TLS 1.3 handshake.
	hsCtx, hsCancel := context.WithTimeout(parentCtx, 10*time.Second)
	ws, _, err := websocket.Dial(hsCtx, wsURL, m.dialOptions(hdr))
	if err != nil {
		hsCancel()
		return
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)
	_, raw, err := ws.Read(hsCtx)
	if err != nil {
		hsCancel()
		_ = ws.CloseNow()
		return
	}
	var ready relayproto.ControlMsg
	if json.Unmarshal(raw, &ready) != nil || ready.Type != "ready" {
		hsCancel()
		_ = ws.CloseNow()
		return
	}
	hsCancel()

	ws.SetReadLimit(relayproto.MaxDataReadLimit)
	// Long-lived session context (NEVER hsCtx!).
	connCtx, connCancel := context.WithCancel(parentCtx)
	rawConn := relayproto.NewChunkedConn(websocket.NetConn(connCtx, ws, websocket.MessageBinary), relayproto.DataWriteChunkSize)

	var peerFP string
	var peerDevID string
	var peerWebSessionID string
	fedMgr := m.getFedManager()
	nextProtos := []string{relayproto.ALPNMux, relayproto.ALPNPair, relayproto.ALPNWeb}
	if fedMgr != nil {
		nextProtos = append(nextProtos, ALPNFedMux, ALPNFedPair)
	}

	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		Certificates:           []tls.Certificate{m.id.Cert},
		ClientAuth:             tls.RequireAnyClientCert,
		NextProtos:             nextProtos,
		VerifyConnection: func(cs tls.ConnectionState) error {
			fp, verr := relayproto.VerifyPeerSPKI(cs, "", "")
			if verr != nil {
				return verr
			}
			switch cs.NegotiatedProtocol {
			case relayproto.ALPNMux:
				m.authMu.Lock()
				dev := m.isAuthorizedLocked(fp)
				m.authMu.Unlock()
				if dev == nil {
					return errors.New("device not authorized or revoked")
				}
				peerFP = fp
				peerDevID = dev.DeviceID
				return nil
			case relayproto.ALPNPair:
				m.authMu.Lock()
				ps := m.pairSession
				ok := ps != nil && !ps.consumed && !ps.locked && time.Now().Before(ps.expiresAt) && m.pairActive < m.maxPairCon
				m.authMu.Unlock()
				if !ok {
					return errors.New("no active pairing session")
				}
				peerFP = fp
				return nil
			case relayproto.ALPNWeb:
				m.authMu.Lock()
				sess := m.authorizedWebSessionByGWFPLocked(fp, m.now())
				m.authMu.Unlock()
				if sess == nil {
					return errors.New("web session not authorized, expired, or revoked")
				}
				peerFP = fp
				peerWebSessionID = sess.WebSessionID
				return nil
			case ALPNFedMux:
				if fedMgr == nil {
					return errors.New("federation unavailable")
				}
				if _, err := fedMgr.VerifyInboundFedHost(fp); err != nil {
					return err
				}
				peerFP = fp
				return nil
			case ALPNFedPair:
				if fedMgr == nil || !fedMgr.HasActiveHostPairing() {
					return errors.New("no active host pairing session")
				}
				peerFP = fp
				return nil
			default:
				return fmt.Errorf("unsupported ALPN: %q", cs.NegotiatedProtocol)
			}
		},
	}

	tlsConn := tls.Server(rawConn, tlsCfg)
	_ = tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tlsConn.HandshakeContext(connCtx); err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return
	}
	_ = tlsConn.SetDeadline(time.Time{})

	// Dial + inner TLS 1.3 handshake completed: release concurrent-handshake semaphore BEFORE entering long-lived session.
	if releaseDialSem != nil {
		releaseDialSem()
	}

	alpn := tlsConn.ConnectionState().NegotiatedProtocol
	switch alpn {
	case relayproto.ALPNPair:
		m.handlePairConn(parentCtx, tlsConn, ws, connCancel, peerFP)
		return
	case relayproto.ALPNMux:
		m.handleMuxConn(tlsConn, ws, connCancel, peerFP, peerDevID, expectedEpoch)
		return
	case relayproto.ALPNWeb:
		m.handleWebMuxConn(tlsConn, ws, connCancel, peerFP, peerWebSessionID, expectedEpoch)
		return
	case ALPNFedPair:
		if fedMgr != nil {
			fedMgr.HandleIncomingFedPairConn(parentCtx, tlsConn, ws, connCancel, peerFP)
			return
		}
	case ALPNFedMux:
		if fedMgr != nil {
			fedMgr.HandleIncomingFedMuxConn(tlsConn, ws, connCancel, peerFP)
			return
		}
	}
	connCancel()
	_ = tlsConn.Close()
	_ = ws.CloseNow()
}

func (m *RelayManager) handlePairConn(parentCtx context.Context, tlsConn *tls.Conn, ws *websocket.Conn, cancel context.CancelFunc, deviceFP string) {
	defer func() {
		cancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
	}()

	m.authMu.Lock()
	if m.pairActive >= m.maxPairCon || m.pairActiveFPs[deviceFP] {
		m.authMu.Unlock()
		return
	}
	m.pairActive++
	m.pairActiveFPs[deviceFP] = true
	m.authMu.Unlock()
	defer func() {
		m.authMu.Lock()
		if m.pairActive > 0 {
			m.pairActive--
		}
		delete(m.pairActiveFPs, deviceFP)
		m.authMu.Unlock()
	}()

	// Split read/write deadlines (never combined SetDeadline across delegate-mobile RTT).
	_ = tlsConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var req relayproto.PairReq
	if err := relayproto.ReadLenJSON(tlsConn, &req, relayproto.MaxPairFrameSize); err != nil {
		return
	}
	_ = tlsConn.SetReadDeadline(time.Time{})

	writePairResp := func(timeout time.Duration, resp relayproto.PairResp) {
		_ = tlsConn.SetWriteDeadline(time.Now().Add(timeout))
		_ = relayproto.WriteLenJSON(tlsConn, resp, relayproto.MaxPairFrameSize)
	}

	cs := tlsConn.ConnectionState()
	cb, err := cs.ExportKeyingMaterial(relayproto.PairCBLabel, nil, 32)
	if err != nil {
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "internal_error", Message: "密钥导出失败",
		})
		return
	}

	// Phase 1: Validate PairProof under authMu and mark ps.inFlight = true WITHOUT persisting or consuming yet.
	m.authMu.Lock()
	ps := m.pairSession
	now := time.Now().UTC()
	if ps == nil {
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "no_active_pairing", Message: "当前无活跃配对会话",
		})
		return
	}
	if ps.inFlight {
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "pair_in_progress", Message: "正在处理另一次配对请求，请稍后重试",
		})
		return
	}
	if ps.consumed || ps.locked {
		code := "locked"
		if ps.consumed {
			code = "expired"
		}
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: code, Message: "配对码已失效或已锁定",
		})
		return
	}
	if now.After(ps.expiresAt) {
		ps.finish()
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "expired", Message: "配对码已过期",
		})
		return
	}
	// Rate-limit 1 attempt/sec on the pairing session
	if !ps.lastAttempt.IsZero() && now.Sub(ps.lastAttempt) < time.Second {
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "rate_limited", Message: "尝试过于频繁，请稍后重试",
		})
		return
	}
	ps.lastAttempt = now

	if req.Version != 1 || !relayproto.VerifyPairProof(req.Proof, ps.code, cb, m.id.SPKIFP, deviceFP) {
		ps.attempts++
		errCode := "invalid_code"
		errMsg := "配对码无效"
		if ps.attempts >= ps.maxAttempts {
			ps.locked = true
			ps.finish()
			errCode = "locked"
			errMsg = "错误次数过多，本次配对码已作废，请在电脑重新生成"
		}
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: errCode, Message: errMsg,
		})
		return
	}
	ps.inFlight = true
	m.authMu.Unlock()
	inFlightHeld := true
	defer func() {
		if inFlightHeld {
			m.authMu.Lock()
			ps.inFlight = false
			m.authMu.Unlock()
		}
	}()

	// Phase 1.5 (unlocked): On-demand delegate-mobile when PC holds an ift1 passport and mobile requests one.
	var delegatedPassport string
	m.runMu.Lock()
	curCfg := m.cfg
	m.runMu.Unlock()
	if req.NeedPassport && relayproto.IsPassportToken(curCfg.RelayToken) && allowPassportForRelayURL(curCfg.RelayURL, curCfg.RelayToken) == nil {
		delCtx, delCancel := context.WithTimeout(parentCtx, 6*time.Second)
		delResp, derr := m.authClient(curCfg).DelegateMobile(delCtx, curCfg.RelayToken)
		delCancel()
		if derr != nil || delResp == nil || !relayproto.IsPassportToken(delResp.Passport) {
			writePairResp(5*time.Second, relayproto.PairResp{
				OK: false, ErrorCode: "delegate_failed", Message: "为手机委派中转通行证失败，请重试",
			})
			return
		}
		curSub := passportSubFromToken(curCfg.RelayToken)
		delParsed, perr := relayproto.ParseFullPassport(delResp.Passport)
		if perr != nil ||
			delParsed.Payload.Scope != relayproto.ScopeFull ||
			(curSub != "" && delParsed.Payload.Sub != curSub) ||
			m.now().Unix() >= delParsed.Payload.EXP ||
			verifyPassportIssuerIfDirAvailable(delResp.Passport) != nil {
			writePairResp(5*time.Second, relayproto.PairResp{
				OK: false, ErrorCode: "delegate_failed", Message: "为手机委派的中转通行证校验失败，请重试",
			})
			return
		}
		delegatedPassport = delResp.Passport
	}

	// Phase 2: Re-acquire authMu, persist authorized_devices.json, consume pair code, and clear inFlight.
	m.authMu.Lock()
	if m.pairSession != ps || ps.consumed || ps.locked || time.Now().UTC().After(ps.expiresAt) {
		ps.inFlight = false
		inFlightHeld = false
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "expired", Message: "配对会话已失效",
		})
		return
	}
	prevDev, hadPrev := m.devices[deviceFP]
	devRand, _ := relayproto.RandomHex(4)
	devName := relayproto.SanitizeMetadata(req.DeviceName, 64)
	if devName == "" {
		devName = "Android Device"
	}
	dev := &AuthorizedDevice{
		DeviceID:    "dev_" + devRand,
		DeviceFP:    deviceFP,
		DeviceName:  devName,
		DeviceModel: relayproto.SanitizeMetadata(req.DeviceModel, 64),
		AppVersion:  relayproto.SanitizeMetadata(req.AppVersion, 32),
		PairedAt:    now,
		LastSeen:    now,
		Revoked:     false,
	}
	m.devices[deviceFP] = dev
	saveErr := withRelayStoreLock(func() error {
		return saveAuthorizedDevicesMapLocked(m.devices)
	})
	if saveErr != nil {
		if hadPrev {
			m.devices[deviceFP] = prevDev
		} else {
			delete(m.devices, deviceFP)
		}
		ps.inFlight = false
		inFlightHeld = false
		m.authMu.Unlock()
		writePairResp(5*time.Second, relayproto.PairResp{
			OK: false, ErrorCode: "persist_failed", Message: "保存授权设备失败",
		})
		return
	}
	ps.consumed = true
	ps.inFlight = false
	inFlightHeld = false
	cp := *dev
	ps.pairedDev = &cp
	ps.finish()
	m.authMu.Unlock()

	writePairResp(10*time.Second, relayproto.PairResp{
		OK:            true,
		DeviceID:      dev.DeviceID,
		PCName:        m.pcName,
		DeviceFP:      deviceFP,
		RelayPassport: delegatedPassport,
	})
}

func (m *RelayManager) handleMuxConn(tlsConn *tls.Conn, ws *websocket.Conn, cancel context.CancelFunc, deviceFP, deviceID string, expectedEpoch uint64) {
	sess, err := yamux.Server(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		cancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return
	}

	as := &activeRelaySession{
		deviceID:  deviceID,
		deviceFP:  deviceFP,
		sess:      sess,
		tlsConn:   tlsConn,
		outerWS:   ws,
		cancel:    cancel,
		createdAt: time.Now(),
	}

	// Atomic post-handshake re-check + registration under authMu (eliminates revoke & stop TOCTOU!).
	var evicted []*activeRelaySession
	m.authMu.Lock()
	if m.stopped || m.sessionEpoch != expectedEpoch {
		m.authMu.Unlock()
		as.closeAll()
		return
	}
	dev := m.isAuthorizedLocked(deviceFP)
	if dev == nil {
		m.authMu.Unlock()
		as.closeAll()
		return
	}
	dev.LastSeen = time.Now().UTC()
	as.deviceID = dev.DeviceID

	if m.activeTotal >= m.maxTotal {
		m.authMu.Unlock()
		as.closeAll()
		return
	}
	set := m.activeSessions[deviceFP]
	if set == nil {
		set = make(map[*activeRelaySession]struct{})
		m.activeSessions[deviceFP] = set
	}
	// Per-device session cap (maxPerDev = 2): evict oldest session if exceeded.
	for len(set) >= m.maxPerDev {
		var oldest *activeRelaySession
		for s := range set {
			if oldest == nil || s.createdAt.Before(oldest.createdAt) {
				oldest = s
			}
		}
		if oldest == nil {
			break
		}
		delete(set, oldest)
		m.activeTotal--
		evicted = append(evicted, oldest)
	}
	set[as] = struct{}{}
	m.activeTotal++
	m.authMu.Unlock()

	for _, old := range evicted {
		old.closeAll()
	}

	defer func() {
		m.authMu.Lock()
		if curSet := m.activeSessions[deviceFP]; curSet != nil {
			if _, ok := curSet[as]; ok {
				delete(curSet, as)
				if m.activeTotal > 0 {
					m.activeTotal--
				}
			}
			if len(curSet) == 0 {
				delete(m.activeSessions, deviceFP)
			}
		}
		nowIdle := m.activeTotal == 0
		m.authMu.Unlock()
		as.closeAll()
		if nowIdle {
			m.runMu.Lock()
			needRefresh := m.pendingControlRefresh
			m.runMu.Unlock()
			if needRefresh {
				m.triggerSmoothControlRefresh()
			}
		}
	}()

	for {
		stream, err := sess.AcceptStream()
		if err != nil {
			return
		}
		rc := &relayStreamConn{
			Conn:           stream,
			transport:      RelayTransportMobileRelay,
			mobileDeviceID: as.deviceID,
			mobileDeviceFP: deviceFP,
		}
		if !m.chanLn.Enqueue(rc) {
			return
		}
	}
}

// RelayAuthFromContext extracts verified RelayAuthContext if the request arrived via Relay, P2P, or Web gateway mTLS.
func RelayAuthFromContext(ctx context.Context) (RelayAuthContext, bool) {
	v, ok := ctx.Value(relayDeviceCtxKey).(RelayAuthContext)
	return v, ok
}

// InjectRelayConnContext is used as http.Server.ConnContext on relayHttpSrv.
func InjectRelayConnContext(ctx context.Context, c net.Conn) context.Context {
	if rc, ok := c.(*relayStreamConn); ok {
		if rc.transport == RelayTransportWeb {
			return context.WithValue(ctx, relayDeviceCtxKey, RelayAuthContext{
				Transport:    RelayTransportWeb,
				WebSessionID: rc.webSessionID,
				GatewayFP:    rc.gatewayFP,
			})
		}
		tr := rc.transport
		if tr == "" {
			tr = RelayTransportMobileRelay
		}
		return context.WithValue(ctx, relayDeviceCtxKey, RelayAuthContext{
			Transport:      tr,
			MobileDeviceID: rc.mobileDeviceID,
			MobileDeviceFP: rc.mobileDeviceFP,
		})
	}
	return ctx
}

// ReadFromDummy satisfies unused io import guard if needed.
var _ = io.EOF
