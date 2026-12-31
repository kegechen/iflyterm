package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
	"wt-mirror/internal/relayproto"
)

const (
	defaultFedDialSemCap          = 4
	defaultFedMaxTotal            = 8
	defaultFedMaxRelayOutbound    = 2 // Hard cap reserving Free-tier mobile slots (§3.2 P0-7)
	defaultFedMaxRelayInbound     = 2
	defaultFedMaxRelayInboundHost = 1
	defaultFedMaxPairCon          = 4
	defaultFedP2PMaxTotal         = 8
	defaultFedP2PMaxInFlight      = 4
	defaultFedP2PCooldown         = 5 * time.Second
	defaultFedP2PBackoff          = 60 * time.Second
	defaultFedRelayIdleTimeout    = 25 * time.Second // Active Idle Reap (§3.2)
	defaultFedP2PCutoverGrace     = 5 * time.Second  // Close Relay within 5s after P2P cutover
	defaultFedP2PIdleTimeout      = 180 * time.Second
	defaultFedReapInterval        = 1 * time.Second
	defaultFedMinDialInterval     = 150 * time.Millisecond // Avoid hitting Relay MaxPendingPerIP=2
	fedSignalNamespacePrefix      = "/_iflyterm/fed/"
)

// --- Federation Context Isolation (separate key from mobile relayDeviceCtxKey!) ---

type fedAuthCtxKeyType struct{}

var fedAuthCtxKey = fedAuthCtxKeyType{}

// FedAuthContext is injected via ConnContext ONLY on the isolated fedHTTP server.
type FedAuthContext struct {
	Principal FedPrincipal
	Transport string // "relay" | "p2p_lan" | "p2p_wan"
}

// FedAuthFromContext retrieves the verified FedAuthContext on fedHTTP requests.
func FedAuthFromContext(ctx context.Context) (FedAuthContext, bool) {
	v, ok := ctx.Value(fedAuthCtxKey).(FedAuthContext)
	return v, ok
}

type fedStreamAddr struct {
	principalID string
	transport   string
}

func (a fedStreamAddr) Network() string {
	return "fed-" + a.transport
}

func (a fedStreamAddr) String() string {
	return "fed://" + a.principalID
}

type fedStreamConn struct {
	net.Conn
	principal FedPrincipal
	transport string
}

func (c *fedStreamConn) RemoteAddr() net.Addr {
	return fedStreamAddr{principalID: c.principal.PrincipalID, transport: c.transport}
}

// InjectFedConnContext is wired as http.Server.ConnContext on fedHTTP.
func InjectFedConnContext(ctx context.Context, c net.Conn) context.Context {
	if fc, ok := c.(*fedStreamConn); ok {
		tr := fc.transport
		if tr == "" {
			tr = FedTransportRelay
		}
		return context.WithValue(ctx, fedAuthCtxKey, FedAuthContext{
			Principal: fc.principal,
			Transport: tr,
		})
	}
	return ctx
}

// --- Active Inbound & Outbound Session Structures ---

type activeFedInboundRelay struct {
	hostFP    string
	sess      *yamux.Session
	tlsConn   *tls.Conn
	outerWS   *websocket.Conn
	cancel    context.CancelFunc
	createdAt time.Time
}

func (s *activeFedInboundRelay) closeAll() {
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

type activeFedP2PSession struct {
	hostFP    string
	principal FedPrincipal
	isLAN     bool
	qConn     *quic.Conn
	tr        *quic.Transport
	demux     *p2p.DemuxPacketConn
	cancel    context.CancelFunc
	createdAt time.Time
	closeOnce sync.Once
}

func (s *activeFedP2PSession) closeAll(reason string) {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.qConn != nil {
			_ = s.qConn.CloseWithError(0, reason)
		}
		if s.tr != nil {
			_ = s.tr.Close()
		}
		if s.demux != nil {
			_ = s.demux.Close()
		}
	})
}

type inFlightFedP2PAttempt struct {
	attemptID     string
	attemptIDRaw  [16]byte
	punchSecret   []byte
	hostFP        string
	principal     FedPrincipal
	expectedEpoch uint64
	targets       []p2p.PunchTarget
	demux         *p2p.DemuxPacketConn
	tr            *quic.Transport
	qListener     *quic.Listener
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	probing       bool
	aborted       bool
	createdAt     time.Time
}

func (a *inFlightFedP2PAttempt) abortAndWait() {
	if a.cancel != nil {
		a.cancel()
	}
	if a.qListener != nil {
		_ = a.qListener.Close()
	}
	if a.done != nil {
		<-a.done
	}
}

func (a *inFlightFedP2PAttempt) closeResources() {
	if a.cancel != nil {
		a.cancel()
	}
	if a.qListener != nil {
		_ = a.qListener.Close()
	}
	if a.tr != nil {
		_ = a.tr.Close()
	}
	if a.demux != nil {
		_ = a.demux.Close()
	}
}

type activeFedPairing struct {
	code               string
	expectedPeerNodeID string
	expectedPeerFP     string
	peerLabel          string
	createdAt          time.Time
	expiresAt          time.Time
	attempts           int
	maxAttempts        int
	lastAttempt        time.Time
	inFlight           bool
	consumed           bool
	locked             bool
	pairedHost         *PairedHost
	doneCh             chan struct{}
	closeOnce          sync.Once
}

func (p *activeFedPairing) finish() {
	p.closeOnce.Do(func() {
		close(p.doneCh)
	})
}

// FedPairStartResult is returned when creating a host-to-host pairing invitation.
type FedPairStartResult struct {
	PairURI   string    `json:"pair_uri"`
	RelayURL  string    `json:"relay_url"`
	NodeID    string    `json:"node_id"`
	HostFP    string    `json:"host_fp"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
	HostLabel string    `json:"host_label"`
}

// FedPairStatusResult reports the active host pairing window status.
type FedPairStatusResult struct {
	Active     bool        `json:"active"`
	Consumed   bool        `json:"consumed"`
	Locked     bool        `json:"locked"`
	Expired    bool        `json:"expired"`
	Attempts   int         `json:"attempts"`
	ExpiresAt  time.Time   `json:"expires_at,omitempty"`
	PairedHost *PairedHost `json:"paired_host,omitempty"`
}

// outboundFedPeer holds per-host outbound Relay short-connection and P2P QUIC transport state.
type outboundFedPeer struct {
	hostFP string
	nodeID string

	// dialMu serializes outbound Relay dials per hostFP (singleflight, P1-5).
	// Lock order: dialMu -> FedManager.authMu -> peer.mu.
	dialMu sync.Mutex

	mu sync.Mutex
	// Relay short connection (actively reaped after 25s idle or 5s post-P2P cutover).
	relaySess      *yamux.Session
	relayTLS       *tls.Conn
	relayWS        *websocket.Conn
	relayTr        *http.Transport
	relayCancel    context.CancelFunc
	relayCreatedAt time.Time

	// P2P QUIC mTLS direct link (ALPN: iflyterm-fed-p2p/1).
	p2pConn          *quic.Conn
	p2pQTr           *quic.Transport
	p2pDemux         *p2p.DemuxPacketConn
	p2pHTTPTr        *http.Transport
	p2pIsLAN         bool
	p2pEstablishedAt time.Time
	p2pCooldownUntil time.Time

	inFlightReqs    atomic.Int32
	lastAppActivity atomic.Int64 // unix nano; updated ONLY by real /fed/v1/* app traffic
	lastRTTMs       atomic.Int64
}

func (p *outboundFedPeer) closeRelayLocked() {
	if p.relayTr != nil {
		p.relayTr.CloseIdleConnections()
		p.relayTr = nil
	}
	if p.relayCancel != nil {
		p.relayCancel()
		p.relayCancel = nil
	}
	if p.relaySess != nil {
		_ = p.relaySess.Close()
		p.relaySess = nil
	}
	if p.relayTLS != nil {
		_ = p.relayTLS.Close()
		p.relayTLS = nil
	}
	if p.relayWS != nil {
		_ = p.relayWS.CloseNow()
		p.relayWS = nil
	}
	p.relayCreatedAt = time.Time{}
}

func (p *outboundFedPeer) closeP2PLocked(reason string) {
	if p.p2pHTTPTr != nil {
		p.p2pHTTPTr.CloseIdleConnections()
		p.p2pHTTPTr = nil
	}
	if p.p2pConn != nil {
		_ = p.p2pConn.CloseWithError(0, reason)
		p.p2pConn = nil
	}
	if p.p2pQTr != nil {
		_ = p.p2pQTr.Close()
		p.p2pQTr = nil
	}
	if p.p2pDemux != nil {
		_ = p.p2pDemux.Close()
		p.p2pDemux = nil
	}
	p.p2pIsLAN = false
	p.p2pEstablishedAt = time.Time{}
}

func (p *outboundFedPeer) closeAll(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeRelayLocked()
	p.closeP2PLocked(reason)
}

func (p *outboundFedPeer) activeTransport() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.p2pConn != nil {
		if p.p2pIsLAN {
			return FedTransportP2PLAN
		}
		return FedTransportP2PWAN
	}
	if p.relaySess != nil && !p.relaySess.IsClosed() {
		return FedTransportRelay
	}
	return FedTransportIdle
}

// deferCloseBody keeps inFlightReqs incremented until the caller closes the HTTP response body.
type deferCloseBody struct {
	io.ReadCloser
	once sync.Once
	fn   func()
}

func (b *deferCloseBody) Close() error {
	var err error
	if b.ReadCloser != nil {
		err = b.ReadCloser.Close()
	}
	b.once.Do(func() {
		if b.fn != nil {
			b.fn()
		}
	})
	return err
}

// FedManager coordinates all cross-host federation networking, pairing, isolated HTTP serving,
// P2P QUIC upgrades, active Relay short-connection reaping, privacy gateway, and audit logging.
// It is physically isolated from RelayManager's mobile device plane (chanLn/dialSem/sessionEpoch).
type FedManager struct {
	id              *relayproto.Identity
	store           *FedStore
	reqs            *FedReqStore
	privacy         *EgressPrivacyGateway
	audit           *FedAuditLogger
	cb              *FedCircuitBreaker
	executor        FedSessionExecutor
	approvalMgr     *fedApprovalManager
	sessionResolver func(rawRef string) string // Normalizes alias:/short: -> conv:<cid>/pid:<n> before loop/grant checks
	hostLabel       string
	fedChanLn       *chanListener
	outerTLS        *tls.Config
	outerHTTPClient *http.Client
	cfgProvider     func() (RelayConfig, bool) // returns (cfg, relayOnline)
	nowFn           func() time.Time

	// Independent resource bounds (never shared with mobile RelayManager!).
	fedDialSem              chan struct{}
	fedMaxTotal             int
	fedMaxRelayOutbound     int
	fedMaxRelayInbound      int
	fedMaxRelayInboundHost  int
	fedMaxPairCon           int
	fedP2PMaxTotal          int
	fedP2PMaxInFlight       int
	fedP2PCooldown          time.Duration
	fedP2PBackoff           time.Duration
	fedP2PPunchTimeout      time.Duration
	relayIdleTimeout        time.Duration
	p2pCutoverRelayGrace    time.Duration
	p2pIdleTimeout          time.Duration
	reapInterval            time.Duration
	minOutboundDialInterval time.Duration

	// Test/platform hooks for P2P UDP/STUN/candidates.
	p2pModeOverride   p2p.Mode
	p2pListenUDPFn    func() (*net.UDPConn, netip.Addr, error)
	p2pLocalCandsFn   func(port int) []p2p.Candidate
	p2pFilterTgtFn    func(cands []p2p.Candidate) []p2p.PunchTarget
	p2pSTUNServers    []string
	p2pSTUNOpts       *p2p.STUNRaceOptions
	dialPaceMu        sync.Mutex
	lastOutboundDial  time.Time

	// authMu guards inbound/outbound sessions, P2P state, pairing state, and fedSessionEpoch.
	authMu               sync.Mutex
	stopped              bool
	fedSessionEpoch      uint64
	onlineNodesFn        func() map[string]bool
	dialingRelayOutbound int // In-flight outbound Relay dials reserved under authMu (P1-5)
	inboundRelay         map[string]map[*activeFedInboundRelay]struct{}
	inboundRelayTotal  int
	fedP2PSessions     map[string]*activeFedP2PSession
	fedInFlightP2P     map[string]*inFlightFedP2PAttempt
	fedP2PLastNeg      map[string]time.Time
	outboundPeers      map[string]*outboundFedPeer
	pairSession        *activeFedPairing
	pairActive         int
	pairActiveFPs      map[string]bool

	reapCancel context.CancelFunc
	stopWg     sync.WaitGroup
}

// FedManagerOptions configures a FedManager instance.
type FedManagerOptions struct {
	Identity    *relayproto.Identity
	Store       *FedStore
	ReqStore    *FedReqStore
	Privacy     *EgressPrivacyGateway
	Audit       *FedAuditLogger
	Executor    FedSessionExecutor
	OuterTLS    *tls.Config
	CfgProvider func() (RelayConfig, bool)
	HostLabel   string
	NowFn       func() time.Time
}

// NewFedManager constructs a physically isolated FedManager and starts its active Relay reaper.
func NewFedManager(opts FedManagerOptions) (*FedManager, error) {
	id := opts.Identity
	if id == nil {
		var err error
		id, err = loadOrCreatePCIdentity()
		if err != nil {
			return nil, err
		}
	}
	store := opts.Store
	if store == nil {
		var err error
		store, err = NewFedStore()
		if err != nil {
			return nil, err
		}
	}
	reqs := opts.ReqStore
	if reqs == nil {
		reqs = NewFedReqStore("")
	}
	priv := opts.Privacy
	if priv == nil {
		priv = NewEgressPrivacyGateway()
	}
	audit := opts.Audit
	if audit == nil {
		audit = NewFedAuditLogger("")
	}
	label := strings.TrimSpace(opts.HostLabel)
	if label == "" {
		h, _ := os.Hostname()
		label = relayproto.SanitizeMetadata(h, 64)
	}
	if label == "" {
		label = "iFlyTerm-Host"
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if opts.OuterTLS != nil {
		tr.TLSClientConfig = opts.OuterTLS.Clone()
	}
	outerCli := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	m := &FedManager{
		id:                      id,
		store:                   store,
		reqs:                    reqs,
		privacy:                 priv,
		audit:                   audit,
		cb:                      NewFedCircuitBreaker(),
		executor:                opts.Executor,
		hostLabel:               label,
		fedChanLn:               newChanListener(64),
		outerTLS:                opts.OuterTLS,
		outerHTTPClient:         outerCli,
		cfgProvider:             opts.CfgProvider,
		nowFn:                   nowFn,
		fedDialSem:              make(chan struct{}, defaultFedDialSemCap),
		fedMaxTotal:             defaultFedMaxTotal,
		fedMaxRelayOutbound:     defaultFedMaxRelayOutbound,
		fedMaxRelayInbound:      defaultFedMaxRelayInbound,
		fedMaxRelayInboundHost:  defaultFedMaxRelayInboundHost,
		fedMaxPairCon:           defaultFedMaxPairCon,
		fedP2PMaxTotal:          defaultFedP2PMaxTotal,
		fedP2PMaxInFlight:       defaultFedP2PMaxInFlight,
		fedP2PCooldown:          defaultFedP2PCooldown,
		fedP2PBackoff:           defaultFedP2PBackoff,
		fedP2PPunchTimeout:      defaultP2PPunchTimeout,
		relayIdleTimeout:        defaultFedRelayIdleTimeout,
		p2pCutoverRelayGrace:    defaultFedP2PCutoverGrace,
		p2pIdleTimeout:          defaultFedP2PIdleTimeout,
		reapInterval:            defaultFedReapInterval,
		minOutboundDialInterval: defaultFedMinDialInterval,
		inboundRelay:            make(map[string]map[*activeFedInboundRelay]struct{}),
		fedP2PSessions:          make(map[string]*activeFedP2PSession),
		fedInFlightP2P:          make(map[string]*inFlightFedP2PAttempt),
		fedP2PLastNeg:           make(map[string]time.Time),
		outboundPeers:           make(map[string]*outboundFedPeer),
		pairActiveFPs:           make(map[string]bool),
	}
	m.cb.nowFn = nowFn
	m.startReaper()
	return m, nil
}

func (m *FedManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// FedListener returns the physically isolated net.Listener feeding ONLY fedHTTP.
func (m *FedManager) FedListener() net.Listener {
	return m.fedChanLn
}

// Store returns the underlying FedStore.
func (m *FedManager) Store() *FedStore { return m.store }

// ReqStore returns the underlying FedReqStore.
func (m *FedManager) ReqStore() *FedReqStore { return m.reqs }

// Privacy returns the underlying EgressPrivacyGateway.
func (m *FedManager) Privacy() *EgressPrivacyGateway { return m.privacy }

// Audit returns the underlying FedAuditLogger.
func (m *FedManager) Audit() *FedAuditLogger { return m.audit }

// SetExecutor wires the session executor (e.g. ExistingTabExecutor in M2).
func (m *FedManager) SetExecutor(exec FedSessionExecutor) {
	m.authMu.Lock()
	m.executor = exec
	m.authMu.Unlock()
}

// SetSessionResolver wires a canonical session key normalizer (alias:/short: -> conv:/pid:)
// invoked BEFORE VisitedChain loop detection and ExposureGrant lookup.
func (m *FedManager) SetSessionResolver(fn func(rawRef string) string) {
	m.authMu.Lock()
	m.sessionResolver = fn
	m.authMu.Unlock()
}

// SetOnlineNodesProvider wires a callback returning currently online peer node_ids from Relay
// so HostStatusViews accurately distinguishes reachable="online"+transport="idle" from "offline" (P1-3, R1).
func (m *FedManager) SetOnlineNodesProvider(fn func() map[string]bool) {
	m.authMu.Lock()
	m.onlineNodesFn = fn
	m.authMu.Unlock()
}

func (m *FedManager) startReaper() {
	ctx, cancel := context.WithCancel(context.Background())
	m.reapCancel = cancel
	m.stopWg.Add(1)
	go func() {
		defer m.stopWg.Done()
		interval := m.reapInterval
		if interval <= 0 {
			interval = defaultFedReapInterval
		}
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				m.reapIdleOutbound()
			}
		}
	}()
}

// reapIdleOutbound actively reaps idle outbound Relay short connections (25s idle or 5s post-P2P)
// and long-idle P2P sessions (180s), protecting mobile Free-tier Relay slots (P0-7).
func (m *FedManager) reapIdleOutbound() {
	now := m.now()
	m.authMu.Lock()
	peers := make([]*outboundFedPeer, 0, len(m.outboundPeers))
	for _, p := range m.outboundPeers {
		peers = append(peers, p)
	}
	m.authMu.Unlock()

	for _, p := range peers {
		if p.inFlightReqs.Load() > 0 {
			continue
		}
		lastAct := time.Unix(0, p.lastAppActivity.Load())
		p.mu.Lock()
		if p.relaySess != nil {
			if p.relaySess.IsClosed() {
				p.closeRelayLocked()
			} else if p.p2pConn != nil && !p.p2pEstablishedAt.IsZero() && now.Sub(p.p2pEstablishedAt) >= m.p2pCutoverRelayGrace {
				// P2P is active: proactively drop Relay within 5s once inFlightReqs == 0.
				p.closeRelayLocked()
			} else if !lastAct.IsZero() && now.Sub(lastAct) >= m.relayIdleTimeout {
				// Active Idle Reap: drop Relay after 25s with no real /fed/v1/* traffic.
				p.closeRelayLocked()
			}
		}
		if p.p2pConn != nil && !lastAct.IsZero() && now.Sub(lastAct) >= m.p2pIdleTimeout {
			p.closeP2PLocked("p2p idle timeout")
		}
		p.mu.Unlock()
	}
}

// Stop shuts down the FedManager, closing all inbound/outbound federation sessions and fedChanLn.
func (m *FedManager) Stop() {
	if m.reapCancel != nil {
		m.reapCancel()
	}
	m.authMu.Lock()
	m.stopped = true
	m.fedSessionEpoch++
	am := m.approvalMgr
	m.approvalMgr = nil
	m.authMu.Unlock()
	if am != nil {
		am.Close()
	}

	m.closeAllFedSessions("federation manager stopped")
	_ = m.fedChanLn.Close()
	m.stopWg.Wait()
	if m.outerHTTPClient != nil {
		m.outerHTTPClient.CloseIdleConnections()
	}
}

func (m *FedManager) setApprovalManager(am *fedApprovalManager) {
	m.authMu.Lock()
	old := m.approvalMgr
	m.approvalMgr = am
	m.authMu.Unlock()
	if old != nil && old != am {
		old.Close()
	}
}

// ApprovalManager returns the attached M3.5 fedApprovalManager (if registered).
func (m *FedManager) ApprovalManager() *fedApprovalManager {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return m.approvalMgr
}

// CloseAllOnRelaySwitch is called when RelayManager stops or switches account/URL.
func (m *FedManager) CloseAllOnRelaySwitch() {
	m.authMu.Lock()
	m.fedSessionEpoch++
	m.authMu.Unlock()
	m.closeAllFedSessions("relay config changed")
}

func (m *FedManager) closeAllFedSessions(reason string) {
	m.authMu.Lock()
	var inRelays []*activeFedInboundRelay
	for fp, set := range m.inboundRelay {
		for s := range set {
			inRelays = append(inRelays, s)
		}
		delete(m.inboundRelay, fp)
	}
	m.inboundRelayTotal = 0

	var p2pSessions []*activeFedP2PSession
	for fp, ps := range m.fedP2PSessions {
		p2pSessions = append(p2pSessions, ps)
		delete(m.fedP2PSessions, fp)
	}
	var p2pAttempts []*inFlightFedP2PAttempt
	for id, att := range m.fedInFlightP2P {
		att.aborted = true
		p2pAttempts = append(p2pAttempts, att)
		delete(m.fedInFlightP2P, id)
	}
	var outPeers []*outboundFedPeer
	for fp, p := range m.outboundPeers {
		outPeers = append(outPeers, p)
		delete(m.outboundPeers, fp)
	}
	m.authMu.Unlock()

	for _, s := range inRelays {
		s.closeAll()
	}
	for _, att := range p2pAttempts {
		att.abortAndWait()
	}
	for _, ps := range p2pSessions {
		ps.closeAll(reason)
	}
	for _, p := range outPeers {
		p.closeAll(reason)
	}
}

// SetLockdown toggles the global federation Kill Switch. Enabling it immediately destroys
// any active pairing window, disconnects all inbound & outbound federation tunnels, and
// cancels all in-flight cross-host tasks via CancelAll (P1-6).
func (m *FedManager) SetLockdown(on bool, reason string) (FedConfig, error) {
	cfg, err := m.store.SetLockdown(on, reason)
	if err != nil {
		return cfg, err
	}
	if on {
		m.authMu.Lock()
		m.fedSessionEpoch++
		if m.pairSession != nil {
			m.pairSession.code = ""
			m.pairSession.locked = true
			m.pairSession.finish()
			m.pairSession = nil
		}
		exec := m.executor
		m.authMu.Unlock()
		m.closeAllFedSessions("federation lockdown engaged")
		if exec != nil {
			exec.CancelAll(context.Background())
		}
	}
	return cfg, nil
}

// RevokeHost marks a paired host revoked, immediately disconnects every inbound & outbound
// Relay + P2P tunnel for that host_fp, and cancels in-flight tasks via CancelByPrincipal (§8).
func (m *FedManager) RevokeHost(selector string) (*PairedHost, error) {
	revoked, err := m.store.RevokeHost(selector)
	if err != nil {
		return nil, err
	}

	var inRelays []*activeFedInboundRelay
	var p2pToClose *activeFedP2PSession
	var p2pAttempts []*inFlightFedP2PAttempt
	var outPeer *outboundFedPeer
	var exec FedSessionExecutor

	m.authMu.Lock()
	if set := m.inboundRelay[revoked.HostFP]; len(set) > 0 {
		for s := range set {
			inRelays = append(inRelays, s)
		}
		m.inboundRelayTotal -= len(set)
		if m.inboundRelayTotal < 0 {
			m.inboundRelayTotal = 0
		}
		delete(m.inboundRelay, revoked.HostFP)
	}
	if ps := m.fedP2PSessions[revoked.HostFP]; ps != nil {
		p2pToClose = ps
		delete(m.fedP2PSessions, revoked.HostFP)
	}
	for id, att := range m.fedInFlightP2P {
		if att.hostFP == revoked.HostFP {
			att.aborted = true
			p2pAttempts = append(p2pAttempts, att)
			delete(m.fedInFlightP2P, id)
		}
	}
	if p := m.outboundPeers[revoked.HostFP]; p != nil {
		outPeer = p
		delete(m.outboundPeers, revoked.HostFP)
	}
	exec = m.executor
	m.authMu.Unlock()

	for _, s := range inRelays {
		s.closeAll()
	}
	for _, att := range p2pAttempts {
		att.abortAndWait()
	}
	if p2pToClose != nil {
		p2pToClose.closeAll("host revoked")
	}
	if outPeer != nil {
		outPeer.closeAll("host revoked")
	}
	if exec != nil {
		exec.CancelByPrincipal(context.Background(), "host:"+revoked.HostFP)
	}
	return revoked, nil
}

// ActiveRelayOutboundCount returns the number of currently open outbound federation Relay sessions.
func (m *FedManager) ActiveRelayOutboundCount() int {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	n := 0
	for _, p := range m.outboundPeers {
		p.mu.Lock()
		if p.relaySess != nil && !p.relaySess.IsClosed() {
			n++
		}
		p.mu.Unlock()
	}
	return n
}

// ActiveFedStats returns counts of inbound Relay, outbound Relay, and active P2P federation sessions.
func (m *FedManager) ActiveFedStats() (inRelay, outRelay, inP2P, outP2P int) {
	m.authMu.Lock()
	inRelay = m.inboundRelayTotal
	inP2P = len(m.fedP2PSessions)
	peers := make([]*outboundFedPeer, 0, len(m.outboundPeers))
	for _, p := range m.outboundPeers {
		peers = append(peers, p)
	}
	m.authMu.Unlock()

	for _, p := range peers {
		p.mu.Lock()
		if p.relaySess != nil && !p.relaySess.IsClosed() {
			outRelay++
		}
		if p.p2pConn != nil {
			outP2P++
		}
		p.mu.Unlock()
	}
	return inRelay, outRelay, inP2P, outP2P
}

// HostStatusViews builds GET /api/fed/hosts with split reachable & transport fields (UI contract R1).
func (m *FedManager) HostStatusViews(onlineNodes map[string]bool) []FedHostStatusView {
	if onlineNodes == nil {
		m.authMu.Lock()
		fn := m.onlineNodesFn
		m.authMu.Unlock()
		if fn != nil {
			onlineNodes = fn()
		}
	}
	hosts := m.store.ListPairedHosts(false)
	out := make([]FedHostStatusView, 0, len(hosts))
	for _, h := range hosts {
		transport := FedTransportIdle
		var rttMs int64

		m.authMu.Lock()
		peer := m.outboundPeers[h.HostFP]
		inP2P := m.fedP2PSessions[h.HostFP]
		inRelaySet := m.inboundRelay[h.HostFP]
		hasInRelay := len(inRelaySet) > 0
		m.authMu.Unlock()

		if peer != nil {
			transport = peer.activeTransport()
			rttMs = peer.lastRTTMs.Load()
		}
		if transport == FedTransportIdle && inP2P != nil {
			if inP2P.isLAN {
				transport = FedTransportP2PLAN
			} else {
				transport = FedTransportP2PWAN
			}
		}
		if transport == FedTransportIdle && hasInRelay {
			transport = FedTransportRelay
		}

		cbOpen, cooldownSec := m.cb.Status(h.HostFP)
		reachable := FedReachableOffline
		if cbOpen {
			reachable = FedReachableCircuitOpen
		} else if transport != FedTransportIdle || (onlineNodes != nil && onlineNodes[h.NodeID]) {
			reachable = FedReachableOnline
		}

		fpShort := h.HostFP
		if len(fpShort) > 8 {
			fpShort = fpShort[:8]
		}
		var lastSeenMs int64
		if !h.LastSeen.IsZero() {
			lastSeenMs = h.LastSeen.UnixMilli()
		}
		var pairedAtMs int64
		if !h.PairedAt.IsZero() {
			pairedAtMs = h.PairedAt.UnixMilli()
		}
		out = append(out, FedHostStatusView{
			Handle:             h.Handle,
			NodeID:             h.NodeID,
			HostFP:             h.HostFP,
			HostFPShort:        fpShort,
			PrincipalID:        "host:" + h.HostFP,
			HostLabel:          h.HostLabel,
			OS:                 h.OS,
			Reachable:          reachable,
			Transport:          transport,
			RTTMs:              rttMs,
			CircuitCooldownSec: cooldownSec,
			LastSeenMs:         lastSeenMs,
			PairedAtMs:         pairedAtMs,
		})
	}
	return out
}

func (m *FedManager) currentRelayConfig() (RelayConfig, bool) {
	if m.cfgProvider != nil {
		return m.cfgProvider()
	}
	cfg, err := loadRelayConfig()
	if err != nil {
		return RelayConfig{}, false
	}
	return cfg, cfg.Enabled && strings.TrimSpace(cfg.EffectiveRelayURL()) != ""
}

func (m *FedManager) dialOptions(hdr http.Header) *websocket.DialOptions {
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

// --- Host-to-Host Pairing (ALPNFedPair = "iflyterm-fed-pair/1", §3.1) ---

// StartHostPairing creates a short-lived 128-bit pairing window for another owned host.
func (m *FedManager) StartHostPairing(ttl time.Duration) (FedPairStartResult, error) {
	if m.store.IsLockdown() {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机全局急停生效中，禁止发起主机配对"}
	}
	if ttl <= 0 || ttl > 30*time.Minute {
		ttl = 5 * time.Minute
	}
	cfg, online := m.currentRelayConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.EffectiveRelayURL()) == "" {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: 400, Code: "relay_not_configured", Message: "请先启用并配置中转服务后再发起主机配对"}
	}
	if !online {
		return FedPairStartResult{}, &FedProtoError{HTTPStatus: 503, Code: "relay_offline", Message: "本机中转控制面当前离线，请确认 Relay 在线后重试"}
	}

	code, err := relayproto.RandomHex(16) // 128-bit CSPRNG
	if err != nil {
		return FedPairStartResult{}, err
	}
	now := m.now().UTC()
	exp := now.Add(ttl)

	uri, err := BuildFedPairURI(cfg.EffectiveRelayURL(), m.id.NodeID, m.id.SPKIFP, code, m.hostLabel)
	if err != nil {
		return FedPairStartResult{}, err
	}

	ps := &activeFedPairing{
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

	return FedPairStartResult{
		PairURI:   uri,
		RelayURL:  cfg.EffectiveRelayURL(),
		NodeID:    m.id.NodeID,
		HostFP:    m.id.SPKIFP,
		Code:      code,
		ExpiresAt: exp,
		HostLabel: m.hostLabel,
	}, nil
}

// HostPairStatus returns the current status of the active host-to-host pairing session.
func (m *FedManager) HostPairStatus() FedPairStatusResult {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	ps := m.pairSession
	if ps == nil {
		return FedPairStatusResult{}
	}
	expired := m.now().UTC().After(ps.expiresAt)
	res := FedPairStatusResult{
		Active:    !ps.consumed && !ps.locked && !expired,
		Consumed:  ps.consumed,
		Locked:    ps.locked,
		Expired:   expired,
		Attempts:  ps.attempts,
		ExpiresAt: ps.expiresAt,
	}
	if ps.pairedHost != nil {
		cp := *ps.pairedHost
		res.PairedHost = &cp
	}
	return res
}

// HasActiveHostPairing reports whether a host-to-host pairing window is open and accepting handshakes.
func (m *FedManager) HasActiveHostPairing() bool {
	if m.store.IsLockdown() {
		return false
	}
	m.authMu.Lock()
	defer m.authMu.Unlock()
	ps := m.pairSession
	return ps != nil && !ps.consumed && !ps.locked && m.now().UTC().Before(ps.expiresAt) && m.pairActive < m.fedMaxPairCon
}

// HandleIncomingFedPairConn handles Host B's responder side of ALPN iflyterm-fed-pair/1.
func (m *FedManager) HandleIncomingFedPairConn(parentCtx context.Context, tlsConn *tls.Conn, ws *websocket.Conn, cancel context.CancelFunc, peerFP string) {
	defer func() {
		cancel()
		_ = tlsConn.Close()
		if ws != nil {
			_ = ws.CloseNow()
		}
	}()

	if m.store.IsLockdown() {
		return
	}
	cs := tlsConn.ConnectionState()
	verifiedFP, verr := relayproto.VerifyPeerSPKI(cs, ALPNFedPair, peerFP)
	if verr != nil {
		return
	}
	peerFP = verifiedFP

	m.authMu.Lock()
	if m.pairActive >= m.fedMaxPairCon || m.pairActiveFPs[peerFP] {
		m.authMu.Unlock()
		return
	}
	m.pairActive++
	m.pairActiveFPs[peerFP] = true
	m.authMu.Unlock()
	defer func() {
		m.authMu.Lock()
		if m.pairActive > 0 {
			m.pairActive--
		}
		delete(m.pairActiveFPs, peerFP)
		m.authMu.Unlock()
	}()

	_ = tlsConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var req FedPairReq
	if err := relayproto.ReadLenJSON(tlsConn, &req, FedMaxPairFrameSize); err != nil {
		return
	}
	_ = tlsConn.SetReadDeadline(time.Time{})

	writeResp := func(resp FedPairResp) {
		_ = tlsConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = relayproto.WriteLenJSON(tlsConn, resp, FedMaxPairFrameSize)
	}

	if m.store.IsLockdown() {
		writeResp(FedPairResp{OK: false, ErrorCode: FedErrLockdownActive, Message: "跨机全局急停已开启，拒绝主机配对"})
		return
	}
	cb, err := cs.ExportKeyingMaterial(FedPairCBLabel, nil, 32)
	if err != nil {
		writeResp(FedPairResp{OK: false, ErrorCode: "internal_error", Message: "密钥导出失败"})
		return
	}

	now := m.now().UTC()
	m.authMu.Lock()
	ps := m.pairSession
	if ps == nil {
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: "no_active_pairing", Message: "当前无活跃主机配对会话"})
		return
	}
	if ps.inFlight {
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: "pair_in_progress", Message: "正在处理另一次配对请求"})
		return
	}
	if ps.consumed || ps.locked {
		code := "locked"
		if ps.consumed {
			code = "expired"
		}
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: code, Message: "配对码已失效或已锁定"})
		return
	}
	if now.After(ps.expiresAt) {
		ps.code = "" // Wipe expired pair code from memory (P2-2).
		ps.finish()
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: "expired", Message: "配对码已过期"})
		return
	}
	if ps.expectedPeerFP != "" && subtle.ConstantTimeCompare([]byte(strings.ToLower(peerFP)), []byte(ps.expectedPeerFP)) != 1 {
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: FedErrPeerFPMismatch, Message: "对端 TLS 证书指纹与手机钉扎指纹不匹配"})
		return
	}
	if ps.expectedPeerNodeID != "" && !strings.EqualFold(req.HostNodeID, ps.expectedPeerNodeID) {
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: FedErrPeerNodeMismatch, Message: "对端 node_id 与手机钉扎节点不匹配"})
		return
	}
	if !ps.lastAttempt.IsZero() && now.Sub(ps.lastAttempt) < time.Second {
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: "rate_limited", Message: "尝试过于频繁，请稍后重试"})
		return
	}
	ps.lastAttempt = now

	if req.Version != 1 || !relayproto.IsLowerHex(req.HostNodeID, 32) ||
		!VerifyFedPairProof(req.Proof, ps.code, cb, m.id.SPKIFP, peerFP) {
		ps.attempts++
		errCode := "invalid_code"
		errMsg := "主机配对码无效"
		if ps.attempts >= ps.maxAttempts {
			ps.locked = true
			ps.code = "" // Wipe locked pair code from memory (P2-2).
			ps.finish()
			errCode = "locked"
			errMsg = "错误次数过多，本次配对码已作废，请重新生成"
		}
		m.authMu.Unlock()
		writeResp(FedPairResp{OK: false, ErrorCode: errCode, Message: errMsg})
		return
	}
	pinnedLabel := ps.peerLabel
	ps.inFlight = true
	m.authMu.Unlock()

	defer func() {
		m.authMu.Lock()
		ps.inFlight = false
		m.authMu.Unlock()
	}()

	hostLabel := strings.TrimSpace(req.HostLabel)
	if hostLabel == "" {
		hostLabel = pinnedLabel
	}
	cfg, _ := m.currentRelayConfig()
	saved, serr := m.store.UpsertPairedHost(&PairedHost{
		HostFP:     peerFP,
		NodeID:     req.HostNodeID,
		HostLabel:  hostLabel,
		OS:         req.OS,
		ProtoCaps:  req.ProtoCaps,
		RelayURL:   cfg.EffectiveRelayURL(),
		AccountSub: passportSubFromToken(cfg.RelayToken),
		PairedAt:   now,
		LastSeen:   now,
	}, "")
	if serr != nil {
		writeResp(FedPairResp{OK: false, ErrorCode: "persist_failed", Message: "保存互信主机失败"})
		return
	}

	m.authMu.Lock()
	ps.consumed = true
	ps.code = "" // Destroy one-time pair code immediately.
	cp := *saved
	ps.pairedHost = &cp
	ps.finish()
	m.authMu.Unlock()

	writeResp(FedPairResp{
		OK:         true,
		HostNodeID: m.id.NodeID,
		HostLabel:  m.hostLabel,
		HostFP:     m.id.SPKIFP,
		OS:         runtime.GOOS,
		ProtoCaps:  []string{"fed/v1", "p2p/1"},
	})
}

// AcceptHostPairing runs Host A's initiator side of ALPN iflyterm-fed-pair/1.
// Enforces lockdown gate and pre-flight Relay URL & account sub consistency before dialing (P0-7, P1-6).
func (m *FedManager) AcceptHostPairing(ctx context.Context, rawURI, preferredHandle string) (*PairedHost, error) {
	if m.store.IsLockdown() {
		return nil, &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机全局急停生效中，禁止接受主机配对"}
	}
	parsed, err := ParseFedPairURI(rawURI)
	if err != nil {
		return nil, err
	}
	if parsed.HostFP == m.id.SPKIFP || parsed.NodeID == m.id.NodeID {
		return nil, &FedProtoError{HTTPStatus: 400, Code: FedErrBadRequest, Message: "不能与本机自身配对"}
	}

	cfg, online := m.currentRelayConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.EffectiveRelayURL()) == "" {
		return nil, &FedProtoError{HTTPStatus: 400, Code: "relay_not_configured", Message: "请先在本机启用并配置中转服务"}
	}
	if !online {
		return nil, &FedProtoError{HTTPStatus: 503, Code: "relay_offline", Message: "本机中转服务未在线，请先确保中转已连接"}
	}

	// Pre-flight check: Relay URL MUST match strictly (P0-7).
	localNorm, err := NormalizeRelayURLForCompare(cfg.EffectiveRelayURL())
	if err != nil {
		return nil, &FedProtoError{HTTPStatus: 400, Code: FedErrRelayURLMismatch, Message: "本机中转地址配置无效"}
	}
	uriNorm, err := NormalizeRelayURLForCompare(parsed.RelayURL)
	if err != nil || localNorm != uriNorm {
		return nil, &FedProtoError{
			HTTPStatus: 400,
			Code:       FedErrRelayURLMismatch,
			Message:    fmt.Sprintf("中转地址不一致：本机为 %s，配对链接为 %s", localNorm, uriNorm),
		}
	}
	if err := allowPassportForRelayURL(cfg.EffectiveRelayURL(), cfg.RelayToken); err != nil {
		return nil, &FedProtoError{HTTPStatus: 400, Code: FedErrAccountSubMismatch, Message: err.Error()}
	}

	// Pre-validate preferredHandle before touching network.
	if strings.TrimSpace(preferredHandle) != "" {
		if _, _, herr := NormalizeAndValidateHostHandle(preferredHandle); herr != nil {
			return nil, herr
		}
	}

	// Dial Relay /v1/connect?purpose=pair toward target hostB node_id.
	ws, rawConn, connCancel, err := m.dialRelayBridge(ctx, cfg, parsed.NodeID, "pair")
	if err != nil {
		return nil, err
	}
	defer func() {
		connCancel()
		_ = ws.CloseNow()
	}()

	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
		InsecureSkipVerify:     true, // Pinned strictly by VerifyConnection below.
		Certificates:           []tls.Certificate{m.id.Cert},
		NextProtos:             []string{ALPNFedPair},
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, verr := relayproto.VerifyPeerSPKI(cs, ALPNFedPair, parsed.HostFP)
			return verr
		},
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	defer tlsConn.Close()

	_ = tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("主机配对 mTLS 握手失败: %w", err)
	}
	_ = tlsConn.SetDeadline(time.Time{})

	cs := tlsConn.ConnectionState()
	cb, err := cs.ExportKeyingMaterial(FedPairCBLabel, nil, 32)
	if err != nil {
		return nil, fmt.Errorf("导出信道绑定密钥失败: %w", err)
	}
	proof, err := ComputeFedPairProof(parsed.Code, cb, parsed.HostFP, m.id.SPKIFP)
	if err != nil {
		return nil, err
	}

	_ = tlsConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err = relayproto.WriteLenJSON(tlsConn, FedPairReq{
		Version:    1,
		Proof:      proof,
		HostNodeID: m.id.NodeID,
		HostLabel:  m.hostLabel,
		OS:         runtime.GOOS,
		ProtoCaps:  []string{"fed/v1", "p2p/1"},
	}, FedMaxPairFrameSize)
	if err != nil {
		return nil, fmt.Errorf("发送主机配对请求失败: %w", err)
	}

	_ = tlsConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var resp FedPairResp
	if err := relayproto.ReadLenJSON(tlsConn, &resp, FedMaxPairFrameSize); err != nil {
		return nil, fmt.Errorf("读取主机配对响应失败: %w", err)
	}
	if !resp.OK {
		return nil, &FedProtoError{HTTPStatus: 403, Code: resp.ErrorCode, Message: resp.Message}
	}
	if resp.HostFP != "" && resp.HostFP != parsed.HostFP {
		return nil, &FedProtoError{HTTPStatus: 403, Code: "fp_mismatch", Message: "对端返回指纹与钉扎指纹不一致"}
	}
	if resp.HostNodeID != "" && resp.HostNodeID != parsed.NodeID {
		return nil, &FedProtoError{HTTPStatus: 403, Code: "node_mismatch", Message: "对端返回 node_id 与配对链接不一致"}
	}

	label := resp.HostLabel
	if label == "" {
		label = parsed.HostLabel
	}
	now := m.now().UTC()
	return m.store.UpsertPairedHost(&PairedHost{
		HostFP:     parsed.HostFP,
		NodeID:     parsed.NodeID,
		HostLabel:  label,
		OS:         resp.OS,
		ProtoCaps:  resp.ProtoCaps,
		RelayURL:   cfg.EffectiveRelayURL(),
		AccountSub: passportSubFromToken(cfg.RelayToken),
		PairedAt:   now,
		LastSeen:   now,
	}, preferredHandle)
}

func (m *FedManager) dialRelayBridge(ctx context.Context, cfg RelayConfig, targetNodeID, purpose string) (*websocket.Conn, net.Conn, context.CancelFunc, error) {
	// Pace outbound Relay dials to avoid colliding with Relay MaxPendingPerIP=2.
	if m.minOutboundDialInterval > 0 {
		m.dialPaceMu.Lock()
		wait := m.minOutboundDialInterval - time.Since(m.lastOutboundDial)
		if wait > 0 {
			m.dialPaceMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, nil, nil, ctx.Err()
			case <-time.After(wait):
			}
			m.dialPaceMu.Lock()
		}
		m.lastOutboundDial = time.Now()
		m.dialPaceMu.Unlock()
	}

	// Acquire bounded fedDialSem (independent from mobile dialSem).
	select {
	case m.fedDialSem <- struct{}{}:
		defer func() { <-m.fedDialSem }()
	case <-ctx.Done():
		return nil, nil, nil, ctx.Err()
	}

	actionQuery := "purpose=" + purpose
	wsURL, urlPath, err := relayproto.BuildRelayWSURL(cfg.EffectiveRelayURL(), relayproto.PathConnect, actionQuery)
	if err != nil {
		return nil, nil, nil, err
	}
	canonHost, err := relayproto.CanonicalHostFromURL(wsURL)
	if err != nil {
		return nil, nil, nil, err
	}
	hdr := make(http.Header)
	if err := relayproto.SignEdgeHeaders(hdr, cfg.RelayToken, canonHost, http.MethodGet, urlPath, targetNodeID, actionQuery, m.now()); err != nil {
		return nil, nil, nil, err
	}

	hsCtx, hsCancel := context.WithTimeout(ctx, 10*time.Second)
	ws, _, err := websocket.Dial(hsCtx, wsURL, m.dialOptions(hdr))
	if err != nil {
		hsCancel()
		return nil, nil, nil, err
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)
	_, raw, err := ws.Read(hsCtx)
	hsCancel()
	if err != nil {
		_ = ws.CloseNow()
		if websocket.CloseStatus(err) == relayproto.ClosePCOffline {
			return nil, nil, nil, &FedProtoError{HTTPStatus: 503, Code: "host_offline", Message: "目标主机当前离线"}
		}
		if websocket.CloseStatus(err) == relayproto.CloseNotBound {
			return nil, nil, nil, &FedProtoError{HTTPStatus: 403, Code: FedErrAccountSubMismatch, Message: "目标主机未绑定到当前账号，请确认两端登录同一账号"}
		}
		return nil, nil, nil, err
	}
	var ready relayproto.ControlMsg
	if json.Unmarshal(raw, &ready) != nil || ready.Type != "ready" {
		_ = ws.CloseNow()
		return nil, nil, nil, errors.New("relay bridge did not return ready")
	}

	ws.SetReadLimit(relayproto.MaxDataReadLimit)
	connCtx, connCancel := context.WithCancel(context.Background())
	rawConn := relayproto.NewChunkedConn(websocket.NetConn(connCtx, ws, websocket.MessageBinary), relayproto.DataWriteChunkSize)
	return ws, rawConn, connCancel, nil
}

// --- Inbound Federal Relay (ALPNFedMux -> fedChanLn ONLY) ---

// VerifyInboundFedHost checks whether hostFP is authorized and federation is not in lockdown.
func (m *FedManager) VerifyInboundFedHost(hostFP string) (*PairedHost, error) {
	if m.store.IsLockdown() {
		return nil, &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机全局急停已开启"}
	}
	h := m.store.GetAuthorizedHost(hostFP)
	if h == nil {
		return nil, &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "主机未配对或已被吊销"}
	}
	return h, nil
}

func principalFromPairedHost(h *PairedHost) FedPrincipal {
	return FedPrincipal{
		Kind:         FedPrincipalOwnedHost,
		PrincipalID:  "host:" + h.HostFP,
		PeerFP:       h.HostFP,
		NodeID:       h.NodeID,
		Handle:       h.Handle,
		DisplayName:  h.HostLabel,
		AccountSub:   h.AccountSub,
		Quota:        DefaultOwnedHostQuota(),
		PrivacyFloor: FedPrivacyPolicyStrict,
	}
}

// HandleIncomingFedMuxConn serves an authenticated ALPNFedMux (iflyterm-fed/1) connection
// and enqueues accepted yamux streams EXCLUSIVELY into m.fedChanLn (physically isolated from mobile chanLn).
func (m *FedManager) HandleIncomingFedMuxConn(tlsConn *tls.Conn, ws *websocket.Conn, cancel context.CancelFunc, peerFP string) {
	cs := tlsConn.ConnectionState()
	verifiedFP, verr := relayproto.VerifyPeerSPKI(cs, ALPNFedMux, peerFP)
	if verr != nil {
		cancel()
		_ = tlsConn.Close()
		if ws != nil {
			_ = ws.CloseNow()
		}
		return
	}
	peerFP = verifiedFP

	m.authMu.Lock()
	expectedEpoch := m.fedSessionEpoch
	m.authMu.Unlock()

	sess, err := yamux.Server(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		cancel()
		_ = tlsConn.Close()
		if ws != nil {
			_ = ws.CloseNow()
		}
		return
	}

	as := &activeFedInboundRelay{
		hostFP:    peerFP,
		sess:      sess,
		tlsConn:   tlsConn,
		outerWS:   ws,
		cancel:    cancel,
		createdAt: m.now(),
	}

	var evicted []*activeFedInboundRelay
	m.authMu.Lock()
	if m.stopped || m.fedSessionEpoch != expectedEpoch || m.store.IsLockdown() {
		m.authMu.Unlock()
		as.closeAll()
		return
	}
	host := m.store.GetAuthorizedHost(peerFP)
	if host == nil {
		m.authMu.Unlock()
		as.closeAll()
		return
	}
	set := m.inboundRelay[peerFP]
	if set == nil {
		set = make(map[*activeFedInboundRelay]struct{})
		m.inboundRelay[peerFP] = set
	}
	// Per-host cap (1): evict oldest for same host.
	for len(set) >= m.fedMaxRelayInboundHost {
		var oldest *activeFedInboundRelay
		for s := range set {
			if oldest == nil || s.createdAt.Before(oldest.createdAt) {
				oldest = s
			}
		}
		if oldest == nil {
			break
		}
		delete(set, oldest)
		m.inboundRelayTotal--
		evicted = append(evicted, oldest)
	}
	if m.inboundRelayTotal >= m.fedMaxRelayInbound {
		// Evict oldest inbound Relay session globally so new host bursts never deadlock.
		var oldestGlobal *activeFedInboundRelay
		var oldestFP string
		for fp, gset := range m.inboundRelay {
			for s := range gset {
				if oldestGlobal == nil || s.createdAt.Before(oldestGlobal.createdAt) {
					oldestGlobal = s
					oldestFP = fp
				}
			}
		}
		if oldestGlobal != nil {
			delete(m.inboundRelay[oldestFP], oldestGlobal)
			if len(m.inboundRelay[oldestFP]) == 0 {
				delete(m.inboundRelay, oldestFP)
			}
			m.inboundRelayTotal--
			evicted = append(evicted, oldestGlobal)
		}
	}
	set[as] = struct{}{}
	m.inboundRelayTotal++
	m.authMu.Unlock()

	for _, old := range evicted {
		old.closeAll()
	}

	m.store.TouchHostLastSeen(peerFP)
	principal := principalFromPairedHost(host)

	defer func() {
		m.authMu.Lock()
		if curSet := m.inboundRelay[peerFP]; curSet != nil {
			if _, ok := curSet[as]; ok {
				delete(curSet, as)
				if m.inboundRelayTotal > 0 {
					m.inboundRelayTotal--
				}
			}
			if len(curSet) == 0 {
				delete(m.inboundRelay, peerFP)
			}
		}
		m.authMu.Unlock()
		as.closeAll()
	}()

	for {
		stream, err := sess.AcceptStream()
		if err != nil {
			return
		}
		fc := &fedStreamConn{
			Conn:      stream,
			principal: principal,
			transport: FedTransportRelay,
		}
		if !m.fedChanLn.Enqueue(fc) {
			return
		}
	}
}

// --- Physically Isolated fedHTTP / fedMux (§2.2, §7.2 C) ---

// NewFedHTTPServer constructs an http.Server bound EXCLUSIVELY to fedMux and InjectFedConnContext.
// It NEVER mounts /ws, /api/agy/*, /admin/*, or mobile /_iflyterm/p2p/*.
func (m *FedManager) NewFedHTTPServer() *http.Server {
	return &http.Server{
		Handler:           m.BuildFedHTTPHandler(),
		ConnContext:       InjectFedConnContext,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

// BuildFedHTTPHandler builds the isolated federation HTTP handler.
func (m *FedManager) BuildFedHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")

		rawPath := ""
		if r.URL != nil {
			rawPath = r.URL.Path
		}
		cleaned := path.Clean(rawPath)
		// Block percent-encoded path obfuscation.
		if r.URL != nil && r.URL.RawPath != "" && r.URL.RawPath != rawPath {
			http.NotFound(w, r)
			return
		}

		// Physically reject anything outside /fed/v1/ and /_iflyterm/fed/p2p/.
		switch {
		case rawPath == p2p.FedSignalPath && cleaned == p2p.FedSignalPath:
			m.handleFedP2PNegotiateHTTP(w, r)
		case rawPath == p2p.FedPingPath && cleaned == p2p.FedPingPath:
			m.handleFedP2PPingHTTP(w, r)
		case rawPath == "/fed/v1/hello" && cleaned == "/fed/v1/hello":
			m.handleFedHello(w, r)
		case rawPath == "/fed/v1/sessions" && cleaned == "/fed/v1/sessions":
			m.handleFedSessions(w, r)
		case rawPath == "/fed/v1/messages" && cleaned == "/fed/v1/messages":
			m.handleFedMessages(w, r)
		case strings.HasPrefix(rawPath, "/fed/v1/reqs/") && strings.HasPrefix(cleaned, "/fed/v1/reqs/"):
			m.handleFedReqs(w, r, rawPath)
		default:
			http.NotFound(w, r)
		}
	})
}

func (m *FedManager) requireFedAuth(w http.ResponseWriter, r *http.Request) (FedAuthContext, bool) {
	if m.store.IsLockdown() {
		writeFedJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":      false,
			"code":    FedErrLockdownActive,
			"message": "跨机全局急停已开启",
		})
		return FedAuthContext{}, false
	}
	auth, ok := FedAuthFromContext(r.Context())
	// P1-1: strict Fail-Closed principal check — Phase 1 ONLY allows verified owned_host with non-empty PrincipalID & PeerFP.
	if !ok || auth.Principal.Kind != FedPrincipalOwnedHost || auth.Principal.PrincipalID == "" || auth.Principal.PeerFP == "" {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrUnauthorized,
			"message": "缺少或不受支持的联邦 mTLS 认证主体",
		})
		return FedAuthContext{}, false
	}
	host := m.store.GetAuthorizedHost(auth.Principal.PeerFP)
	if host == nil {
		writeFedJSON(w, http.StatusForbidden, map[string]any{
			"ok":      false,
			"code":    FedErrUnauthorized,
			"message": "主机未授权或已被吊销",
		})
		return FedAuthContext{}, false
	}
	auth.Principal.NodeID = host.NodeID
	auth.Principal.Handle = host.Handle
	auth.Principal.DisplayName = host.HostLabel
	m.store.TouchHostLastSeen(host.HostFP)
	return auth, true
}

func writeFedJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (m *FedManager) handleFedHello(w http.ResponseWriter, r *http.Request) {
	auth, ok := m.requireFedAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	writeFedJSON(w, http.StatusOK, FedHelloResponse{
		OK:             true,
		ProtoVer:       FedProtoVersion,
		NodeID:         m.id.NodeID,
		HostLabel:      m.hostLabel,
		OS:             runtime.GOOS,
		SupportedTiers: []string{FedTierReadOnly, FedTierControlledTask},
		PrincipalKind:  auth.Principal.Kind,
		PrivacyPolicy:  FedPrivacyPolicyStrict,
	})
}

func (m *FedManager) handleFedSessions(w http.ResponseWriter, r *http.Request) {
	auth, ok := m.requireFedAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	m.authMu.Lock()
	exec := m.executor
	m.authMu.Unlock()

	var sessions []FedExposedSessionSummary
	if exec != nil {
		list, err := exec.ListExposedSessions(r.Context(), auth.Principal, m.privacy)
		if err != nil {
			code, msg := SanitizeErrorForRemote(err, "list_sessions_failed")
			writeFedJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": code, "message": msg})
			return
		}
		// Defense in depth: guarantee every metadata field passes through EgressPrivacyGateway.
		for _, item := range list {
			item.Title = m.privacy.InspectMetadata(item.Title, nil, 80)
			item.Alias = m.privacy.InspectMetadata(item.Alias, nil, 32)
			item.WorkspaceName = m.privacy.InspectMetadata(item.WorkspaceName, nil, 64)
			item.RoleBadge = m.privacy.InspectMetadata(item.RoleBadge, nil, 32)
			sessions = append(sessions, item)
		}
	} else {
		// Fallback from active grants in store when no executor is attached yet.
		now := m.now()
		for _, g := range m.store.ListActiveExposures() {
			if !g.AllowsPrincipal(auth.Principal, now) {
				continue
			}
			sessions = append(sessions, FedExposedSessionSummary{
				SessionKey:    g.SessionKey,
				Tier:          g.Tier,
				UnsafeSoftCLI: g.UnsafeSoftCLI,
				ExpiresAtMs:   g.ExpiresAtMs,
			})
		}
	}
	writeFedJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"sessions": sessions,
	})
}

func (m *FedManager) handleFedMessages(w http.ResponseWriter, r *http.Request) {
	started := m.now()
	auth, ok := m.requireFedAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, fedHardMaxMsgBytes+8*1024)
	var req FedMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeFedJSON(w, http.StatusBadRequest, FedMessageResponse{OK: false, ErrorCode: FedErrBadRequest, Message: "无效的跨机消息 JSON"})
		return
	}
	if len(req.Body) > fedHardMaxMsgBytes {
		writeFedJSON(w, http.StatusRequestEntityTooLarge, FedMessageResponse{OK: false, ErrorCode: FedErrPrivacyBlocked, RuleID: RulePayloadTooBig, Message: "消息正文超过 64 KiB 上限"})
		return
	}

	env := req.Envelope
	// Normalize alias:/short: target session references to canonical conv:<cid>/pid:<n>
	// BEFORE VisitedChain cycle detection and ExposureGrant lookup (M2 security invariant).
	m.authMu.Lock()
	resolver := m.sessionResolver
	m.authMu.Unlock()
	if resolver != nil && strings.TrimSpace(env.ToSession) != "" {
		if canonical := strings.TrimSpace(resolver(env.ToSession)); canonical != "" {
			env.ToSession = canonical
		}
	}
	if err := ValidateFedEnvelope(&env, m.id.NodeID, env.ToSession, m.now()); err != nil {
		pe, _ := err.(*FedProtoError)
		status := http.StatusBadRequest
		code := FedErrBadRequest
		if pe != nil {
			status = pe.HTTPStatus
			code = pe.Code
		}
		// P1-4: never pass unsanitized req.Body into audit before InspectAndSanitize.
		m.logInboundAudit(auth, env, "REJECT", nil, nil, "", code, started)
		writeFedJSON(w, status, FedMessageResponse{OK: false, ErrorCode: code, Message: err.Error()})
		return
	}

	// P0-1: Verify target node matches self and sender matches authenticated mTLS principal (no spoofing!).
	if env.ToHostID == "" || !strings.EqualFold(env.ToHostID, m.id.NodeID) {
		m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrBadRequest, started)
		writeFedJSON(w, http.StatusBadRequest, FedMessageResponse{OK: false, ErrorCode: FedErrBadRequest, Message: "目标主机 node_id 不匹配本机"})
		return
	}
	if env.FromHostID != "" && auth.Principal.NodeID != "" && !strings.EqualFold(env.FromHostID, auth.Principal.NodeID) {
		m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrUnauthorized, started)
		writeFedJSON(w, http.StatusForbidden, FedMessageResponse{OK: false, ErrorCode: FedErrUnauthorized, Message: "发送方 from_host_id 与 mTLS 认证主机不一致"})
		return
	}
	env.FromHostID = auth.Principal.NodeID
	env.FromHostHandle = auth.Principal.Handle
	env.PrincipalKind = auth.Principal.Kind

	// P1-3: Global per-principal rate limit BEFORE session/grant lookup to block random ToSession floods.
	if !m.reqs.CheckPrincipalRateLimit(auth.Principal.PrincipalID, auth.Principal.Quota) {
		m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrRateLimited, started)
		writeFedJSON(w, http.StatusTooManyRequests, FedMessageResponse{OK: false, ErrorCode: FedErrRateLimited, Message: "主体请求频率超限"})
		return
	}

	// P0-1: ALL session-deliverable kinds (req, note, ping) MUST hold a valid active Exposure Grant!
	var grant *FedExposureGrant
	if env.Kind == "req" || env.Kind == "note" || env.Kind == "ping" {
		grant = m.store.GetActiveExposureForSession(env.ToSession)
		if grant == nil || !grant.AllowsPrincipal(auth.Principal, m.now()) {
			m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrExposureClosed, started)
			writeFedJSON(w, http.StatusForbidden, FedMessageResponse{OK: false, ErrorCode: FedErrExposureClosed, Message: "目标会话未开启跨机暴露或未对当前主机授权"})
			return
		}
		if env.Kind == "req" && !grant.AllowsTier(env.RequestedTier) {
			m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrTierDenied, started)
			writeFedJSON(w, http.StatusForbidden, FedMessageResponse{OK: false, ErrorCode: FedErrTierDenied, Message: "目标会话未开放所请求的权限档位"})
			return
		}
		if len(req.Body) > grant.MaxMsgBytes {
			m.logInboundAudit(auth, env, "REJECT", nil, nil, "", RulePayloadTooBig, started)
			writeFedJSON(w, http.StatusRequestEntityTooLarge, FedMessageResponse{OK: false, ErrorCode: FedErrPrivacyBlocked, RuleID: RulePayloadTooBig, Message: "消息正文超过该会话允许的最大长度"})
			return
		}
		// Per-(principal, target_session) rate limit AFTER valid Grant lookup (P1-3).
		if !m.reqs.CheckRateLimit(auth.Principal.PrincipalID, env.ToSession, auth.Principal.Quota) {
			m.logInboundAudit(auth, env, "REJECT", nil, nil, "", FedErrRateLimited, started)
			writeFedJSON(w, http.StatusTooManyRequests, FedMessageResponse{OK: false, ErrorCode: FedErrRateLimited, Message: "目标会话请求频率超限"})
			return
		}
	}

	// Sanitize inbound body before passing anywhere near local session / audit.
	var roots []string
	if grant != nil {
		roots = grant.AllowedRoots
	}
	privRes := m.privacy.InspectAndSanitize(req.Body, roots)
	if privRes.Decision == PrivacyBlock {
		m.logInboundAudit(auth, env, string(PrivacyBlock), privRes.RuleIDs, privRes.Redactions, "", FedErrPrivacyBlocked, started)
		writeFedJSON(w, http.StatusUnprocessableEntity, FedMessageResponse{
			OK:        false,
			ErrorCode: FedErrPrivacyBlocked,
			RuleID:    privRes.RuleID,
			Message:   privRes.Message,
		})
		return
	}

	// P1-2 & P1-1: For kind=="done" or "reject", atomically persist terminal state + sanitized ResultBody.
	var donePayload *SanitizedPayload
	if env.Kind == "done" || env.Kind == "reject" {
		p := privRes.Payload
		donePayload = &p
	}
	rec, dup, err := m.reqs.ReserveOrCheckInboundWithResult(env, auth.Principal, env.ToSession, donePayload)
	if err != nil {
		pe, _ := err.(*FedProtoError)
		status := http.StatusUnprocessableEntity
		code := FedErrBadRequest
		if pe != nil {
			status = pe.HTTPStatus
			code = pe.Code
		}
		m.logInboundAudit(auth, env, "REJECT", nil, nil, privRes.Payload.Text(), code, started)
		writeFedJSON(w, status, FedMessageResponse{OK: false, ErrorCode: code, Message: err.Error()})
		return
	}
	if dup {
		status := http.StatusAccepted
		resp := FedMessageResponse{OK: true, ReqID: env.ReqID}
		if rec != nil {
			resp.State = rec.State
			resp.EventSeq = rec.EventSeq
		}
		writeFedJSON(w, status, resp)
		return
	}

	m.authMu.Lock()
	exec := m.executor
	m.authMu.Unlock()

	// P1-2: Push cancel invokes executor.Cancel synchronously.
	if env.Kind == "cancel" && exec != nil {
		_ = exec.Cancel(r.Context(), env.ReqID)
	}

	if exec != nil && (env.Kind == "req" || env.Kind == "note" || env.Kind == "ping") {
		delRes, derr := exec.Deliver(r.Context(), auth.Principal, grant, env, privRes.Payload, req.QueueIfBusy)
		if derr != nil {
			code, msg := SanitizeErrorForRemote(derr, "deliver_failed")
			_, _ = m.reqs.TransitionState(env.ReqID, auth.Principal.PrincipalID, FedReqStateRejected, code, "")
			m.logInboundAudit(auth, env, "REJECT", privRes.RuleIDs, privRes.Redactions, privRes.Payload.Text(), code, started)
			writeFedJSON(w, http.StatusInternalServerError, FedMessageResponse{OK: false, ErrorCode: code, Message: msg})
			return
		}
		if delRes.Busy && !delRes.Queued {
			_, _ = m.reqs.TransitionState(env.ReqID, auth.Principal.PrincipalID, FedReqStateRejected, FedErrSessionBusy, "")
			m.logInboundAudit(auth, env, "REJECT", privRes.RuleIDs, privRes.Redactions, privRes.Payload.Text(), FedErrSessionBusy, started)
			writeFedJSON(w, http.StatusConflict, FedMessageResponse{
				OK:        false,
				ReqID:     env.ReqID,
				ErrorCode: FedErrSessionBusy,
				RunState:  delRes.RunState,
				Message:   "目标会话当前忙碌，未强行抢占",
			})
			return
		}
		m.logInboundAudit(auth, env, string(privRes.Decision), privRes.RuleIDs, privRes.Redactions, privRes.Payload.Text(), "", started)
		writeFedJSON(w, http.StatusAccepted, FedMessageResponse{
			OK:       true,
			ReqID:    rec.ReqID,
			State:    rec.State,
			EventSeq: rec.EventSeq,
			Queued:   delRes.Queued,
		})
		return
	}

	m.logInboundAudit(auth, env, string(privRes.Decision), privRes.RuleIDs, privRes.Redactions, privRes.Payload.Text(), "", started)
	writeFedJSON(w, http.StatusAccepted, FedMessageResponse{
		OK:       true,
		ReqID:    rec.ReqID,
		State:    rec.State,
		EventSeq: rec.EventSeq,
	})
}

func (m *FedManager) handleFedReqs(w http.ResponseWriter, r *http.Request, rawPath string) {
	auth, ok := m.requireFedAuth(w, r)
	if !ok {
		return
	}
	suffix := strings.TrimPrefix(rawPath, "/fed/v1/reqs/")
	if suffix == "" {
		http.NotFound(w, r)
		return
	}

	// POST /fed/v1/reqs/{req_id}/cancel
	if strings.HasSuffix(suffix, "/cancel") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		reqID := strings.TrimSuffix(suffix, "/cancel")
		if reqID == "" || strings.Contains(reqID, "/") {
			http.NotFound(w, r)
			return
		}
		rec, err := m.reqs.TransitionState(reqID, auth.Principal.PrincipalID, FedReqStateClosed, "cancelled_by_caller", "")
		if err != nil {
			pe, _ := err.(*FedProtoError)
			status := http.StatusNotFound
			code := FedErrNotFound
			if pe != nil {
				status = pe.HTTPStatus
				code = pe.Code
			}
			writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": err.Error()})
			return
		}
		m.authMu.Lock()
		exec := m.executor
		m.authMu.Unlock()
		if exec != nil {
			_ = exec.Cancel(r.Context(), reqID)
		}
		writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "req": rec})
		return
	}

	// GET /fed/v1/reqs/{req_id}
	if strings.Contains(suffix, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	rec, err := m.reqs.GetForPrincipal(suffix, auth.Principal.PrincipalID)
	if err != nil {
		pe, _ := err.(*FedProtoError)
		status := http.StatusNotFound
		code := FedErrNotFound
		if pe != nil {
			status = pe.HTTPStatus
			code = pe.Code
		}
		writeFedJSON(w, status, map[string]any{"ok": false, "code": code, "message": err.Error()})
		return
	}
	writeFedJSON(w, http.StatusOK, map[string]any{"ok": true, "req": rec})
}

func (m *FedManager) logInboundAudit(auth FedAuthContext, env FedEnvelope, decision string, ruleIDs []string, redactions map[string]int, previewSrc, errCode string, started time.Time) {
	if m.audit == nil {
		return
	}
	fpShort := auth.Principal.PeerFP
	if len(fpShort) > 8 {
		fpShort = fpShort[:8]
	}
	var preview, shaPfx string
	if previewSrc != "" && decision != string(PrivacyBlock) {
		preview = buildDoubleRedactedPreview(previewSrc, fedAuditPreviewMaxRunes)
		shaPfx = sha256Prefix16(previewSrc)
	}
	_ = m.audit.Append(FedAuditEntry{
		TS:                  m.now().UnixMilli(),
		Direction:           "inbound",
		ReqID:               env.ReqID,
		MsgID:               env.MsgID,
		TraceID:             env.TraceID,
		Hop:                 env.HopCount,
		MaxHops:             env.MaxHops,
		PeerKind:            auth.Principal.Kind,
		PeerHostFPShort:     fpShort,
		PeerHandle:          auth.Principal.Handle,
		Decision:            decision,
		RuleIDs:             ruleIDs,
		Redactions:          redactions,
		PayloadSHA256Prefix: shaPfx,
		SanitizedPreview:    preview,
		Transport:           auth.Transport,
		LatencyMs:           m.now().Sub(started).Milliseconds(),
		ErrorCode:           errCode,
	})
}

// --- Inbound Federation P2P Signaling & QUIC mTLS (ALPN: p2p.FedALPN = "iflyterm-fed-p2p/1") ---

func (m *FedManager) validateFedP2PSignalReq(w http.ResponseWriter, r *http.Request) (FedAuthContext, bool) {
	auth, ok := m.requireFedAuth(w, r)
	if !ok {
		return FedAuthContext{}, false
	}
	if r.Host != p2p.FedSignalHost {
		http.Error(w, "Forbidden: invalid federation signal host", http.StatusForbidden)
		return FedAuthContext{}, false
	}
	if len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Sec-Fetch-Site")) > 0 {
		http.Error(w, "Forbidden: browser headers not permitted", http.StatusForbidden)
		return FedAuthContext{}, false
	}
	return auth, true
}

func (m *FedManager) handleFedP2PPingHTTP(w http.ResponseWriter, r *http.Request) {
	auth, ok := m.validateFedP2PSignalReq(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != FedTransportP2PLAN && auth.Transport != FedTransportP2PWAN {
		http.Error(w, "Forbidden: ping requires federation p2p transport", http.StatusForbidden)
		return
	}
	writeFedJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"transport": auth.Transport,
	})
}

func (m *FedManager) effectiveFedP2PMode() p2p.Mode {
	if m.p2pModeOverride.Valid() {
		return m.p2pModeOverride
	}
	return configuredP2PModeFromEnv()
}

func (m *FedManager) listenFedP2PUDP4() (*net.UDPConn, netip.Addr, error) {
	if m.p2pListenUDPFn != nil {
		return m.p2pListenUDPFn()
	}
	return p2p.ListenBestUDP4()
}

func (m *FedManager) collectFedLocalP2PCandidates(localPort int, boundIP netip.Addr) []p2p.Candidate {
	if m.p2pLocalCandsFn != nil {
		return m.p2pLocalCandsFn(localPort)
	}
	raw := p2p.CollectLocalLANCandidates(localPort, defaultP2PLANCandLimit)
	if boundIP.IsValid() && boundIP.Is4() {
		bc := p2p.Candidate{
			Type: p2p.CandidateLAN,
			IP:   boundIP.String(),
			Port: localPort,
			Prio: boundPhysicalLANPrio,
		}
		if norm, err := p2p.ValidateCandidate(bc); err == nil {
			merged := append([]p2p.Candidate{norm}, raw...)
			return p2p.FilterCandidates(merged, defaultP2PLANCandLimit)
		}
	}
	return raw
}

func (m *FedManager) filterFedClientTargets(cands []p2p.Candidate, mode p2p.Mode) ([]p2p.PunchTarget, []p2p.Candidate, bool) {
	if m.p2pFilterTgtFn != nil {
		tgts := m.p2pFilterTgtFn(cands)
		hasLAN := false
		for _, t := range tgts {
			if t.IsLAN {
				hasLAN = true
			}
		}
		return tgts, nil, hasLAN
	}
	validated := p2p.ValidateCandidates(cands, p2p.MaxCandidates)
	var allowed, peerSrflx []p2p.Candidate
	hasLAN := false
	for _, c := range validated {
		if mode == p2p.ModeLANOnly && c.Type != p2p.CandidateLAN {
			continue
		}
		allowed = append(allowed, c)
		if c.Type == p2p.CandidateLAN {
			hasLAN = true
		} else if c.Type == p2p.CandidateSrflx {
			peerSrflx = append(peerSrflx, c)
		}
	}
	return p2p.TargetsFromCandidates(allowed), peerSrflx, hasLAN
}

func (m *FedManager) handleFedP2PNegotiateHTTP(w http.ResponseWriter, r *http.Request) {
	auth, ok := m.validateFedP2PSignalReq(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != FedTransportRelay {
		writeFedJSON(w, http.StatusConflict, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.FedALPN,
			ErrorCode: "already_p2p",
			Message:   "negotiate is only permitted over relay transport",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, p2p.MaxNegotiateBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeFedJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK: false, ProtoVer: p2p.ProtoVersion, ALPN: p2p.FedALPN, ErrorCode: "bad_request", Message: "invalid negotiate body",
		})
		return
	}
	var req p2p.NegotiateRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil {
		writeFedJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK: false, ProtoVer: p2p.ProtoVersion, ALPN: p2p.FedALPN, ErrorCode: "bad_request", Message: "invalid negotiate JSON",
		})
		return
	}
	if err := p2p.ValidateNegotiateRequestWithALPN(&req, p2p.FedALPN); err != nil {
		writeFedJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK: false, ProtoVer: p2p.ProtoVersion, AttemptID: req.AttemptID, ALPN: p2p.FedALPN, ErrorCode: "bad_request", Message: err.Error(),
		})
		return
	}

	status, resp := m.handleFedP2PNegotiate(r.Context(), auth.Principal, &req)
	writeFedJSON(w, status, resp)
}

func (m *FedManager) handleFedP2PNegotiate(reqCtx context.Context, principal FedPrincipal, req *p2p.NegotiateRequest) (int, p2p.NegotiateResponse) {
	effectiveMode := resolveAttemptP2PMode(m.effectiveFedP2PMode(), req.Mode)
	failResp := func(status int, code, msg string) (int, p2p.NegotiateResponse) {
		return status, p2p.NegotiateResponse{
			OK: false, ProtoVer: p2p.ProtoVersion, AttemptID: req.AttemptID, ALPN: p2p.FedALPN,
			Mode: effectiveMode, ErrorCode: code, Message: msg,
		}
	}
	if effectiveMode == p2p.ModeOff {
		return failResp(http.StatusOK, "disabled", "p2p disabled on server")
	}
	attemptIDRaw, err := p2p.DecodeAttemptID(req.AttemptID)
	if err != nil {
		return failResp(http.StatusBadRequest, "bad_request", err.Error())
	}
	punchSecret, err := p2p.DecodePunchSecret(req.PunchSecret)
	if err != nil {
		return failResp(http.StatusBadRequest, "bad_request", err.Error())
	}
	targets, peerSrflx, hasPeerLAN := m.filterFedClientTargets(req.Candidates, effectiveMode)
	if len(targets) == 0 {
		return failResp(http.StatusOK, "no_candidates", "no valid IPv4 candidates from peer")
	}

	now := m.now()
	probeCtx, probeCancel := context.WithCancel(reqCtx)
	hostFP := principal.PeerFP

	m.authMu.Lock()
	if m.stopped || m.store.IsLockdown() {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "disabled", "federation stopped or in lockdown")
	}
	if m.store.GetAuthorizedHost(hostFP) == nil {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusForbidden, "unauthorized", "host not authorized or revoked")
	}
	if m.fedP2PCooldown > 0 {
		if last := m.fedP2PLastNeg[hostFP]; !last.IsZero() && now.Sub(last) < m.fedP2PCooldown {
			m.authMu.Unlock()
			probeCancel()
			return failResp(http.StatusTooManyRequests, "rate_limited", "negotiate cooldown active")
		}
	}
	if _, dup := m.fedInFlightP2P[req.AttemptID]; dup {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusBadRequest, "duplicate_attempt", "attempt_id already in flight")
	}
	if len(m.fedInFlightP2P) >= m.fedP2PMaxInFlight {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "busy", "too many concurrent federation p2p attempts")
	}
	if _, exists := m.fedP2PSessions[hostFP]; !exists && len(m.fedP2PSessions) >= m.fedP2PMaxTotal {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "busy", "federation p2p session capacity reached")
	}

	probeAttempt := &inFlightFedP2PAttempt{
		attemptID:     req.AttemptID,
		hostFP:        hostFP,
		principal:     principal,
		expectedEpoch: m.fedSessionEpoch,
		ctx:           probeCtx,
		cancel:        probeCancel,
		done:          make(chan struct{}),
		probing:       true,
		createdAt:     now,
	}
	m.fedInFlightP2P[req.AttemptID] = probeAttempt
	m.fedP2PLastNeg[hostFP] = now
	m.authMu.Unlock()

	ownsProbeSlot := true
	defer func() {
		if ownsProbeSlot {
			m.authMu.Lock()
			if cur := m.fedInFlightP2P[req.AttemptID]; cur == probeAttempt {
				delete(m.fedInFlightP2P, req.AttemptID)
			}
			m.authMu.Unlock()
			probeCancel()
			close(probeAttempt.done)
		}
	}()

	udpConn, boundIP, err := m.listenFedP2PUDP4()
	if err != nil {
		return failResp(http.StatusOK, "socket_error", "failed to bind UDP socket")
	}
	localPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	localLANCands := m.collectFedLocalP2PCandidates(localPort, boundIP)
	demux := p2p.NewDemuxPacketConn(udpConn)
	ownsDemux := true
	defer func() {
		if ownsDemux {
			_ = demux.Close()
		}
	}()

	localNATType := p2p.NATUnknown
	var localSrflx []p2p.Candidate
	if effectiveMode == p2p.ModeAuto && len(m.p2pSTUNServers) > 0 {
		opts := p2p.STUNRaceOptions{
			Deadline:       p2p.DefaultSTUNDeadline,
			Grace:          p2p.DefaultSTUNGrace,
			ResolveTimeout: p2p.DefaultSTUNResolveTimeout,
		}
		if m.p2pSTUNOpts != nil {
			opts = *m.p2pSTUNOpts
		}
		stunCtx, stunCancel := context.WithTimeout(probeCtx, opts.Deadline)
		stunRes, stunErr := p2p.RaceSTUN(stunCtx, demux, m.p2pSTUNServers, opts)
		stunCancel()
		if stunErr == nil && stunRes != nil {
			if stunRes.NATType != "" {
				localNATType = stunRes.NATType
			}
			if cand, ok := stunRes.Candidate(defaultServerSrflxPrio); ok {
				localSrflx = append(localSrflx, cand)
			}
		}
	}

	localCands := append(append([]p2p.Candidate(nil), localLANCands...), localSrflx...)
	if m.p2pLocalCandsFn == nil {
		localCands = p2p.FilterCandidates(localCands, p2p.MaxCandidates)
	}
	if len(localCands) == 0 {
		return failResp(http.StatusOK, "no_candidates", "no usable local IPv4 candidates")
	}
	sameEgress := p2p.DetectSameEgress(localSrflx, peerSrflx)
	peerNAT := strings.ToLower(strings.TrimSpace(req.NATType))
	if !sameEgress && localNATType == p2p.NATSymmetric && peerNAT == p2p.NATSymmetric && !(hasPeerLAN && len(localLANCands) > 0) {
		return http.StatusOK, p2p.NegotiateResponse{
			OK: false, ProtoVer: p2p.ProtoVersion, AttemptID: req.AttemptID, ALPN: p2p.FedALPN,
			Mode: effectiveMode, NATType: localNATType, ErrorCode: "symmetric_nat", Message: "both peers behind symmetric NAT",
		}
	}

	// Strictly pin p2p.FedALPN ("iflyterm-fed-p2p/1") and verify paired_hosts.json authorization!
	verifyPeer := func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
		if err := p2p.VerifyPeerSPKI(hostFP)(rawCerts, verifiedChains); err != nil {
			return err
		}
		if _, err := m.VerifyInboundFedHost(hostFP); err != nil {
			return err
		}
		return nil
	}
	tlsCfg, err := p2p.BuildServerTLSConfigWithALPN(m.id.Cert, p2p.FedALPN, verifyPeer)
	if err != nil {
		return failResp(http.StatusInternalServerError, "tls_error", "failed to build federation p2p TLS config")
	}

	tr := &quic.Transport{Conn: demux}
	qListener, err := tr.Listen(tlsCfg, p2p.NewQUICConfig())
	if err != nil {
		_ = tr.Close()
		return failResp(http.StatusOK, "listen_error", "failed to start federation QUIC listener")
	}
	ownsDemux = false

	punchTimeout := m.fedP2PPunchTimeout
	if punchTimeout <= 0 || punchTimeout > time.Duration(p2p.MaxPunchWindowMS)*time.Millisecond {
		punchTimeout = defaultP2PPunchTimeout
	}
	attemptCtx, attemptCancel := context.WithTimeout(context.Background(), punchTimeout)
	attempt := &inFlightFedP2PAttempt{
		attemptID:     req.AttemptID,
		attemptIDRaw:  attemptIDRaw,
		punchSecret:   punchSecret,
		hostFP:        hostFP,
		principal:     principal,
		expectedEpoch: probeAttempt.expectedEpoch,
		targets:       targets,
		demux:         demux,
		tr:            tr,
		qListener:     qListener,
		ctx:           attemptCtx,
		cancel:        attemptCancel,
		done:          make(chan struct{}),
		createdAt:     now,
	}

	m.authMu.Lock()
	if m.stopped || probeAttempt.aborted || m.fedSessionEpoch != probeAttempt.expectedEpoch || m.store.IsLockdown() {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "disabled", "federation stopped or lockdown active")
	}
	if m.store.GetAuthorizedHost(hostFP) == nil {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusForbidden, "unauthorized", "host revoked")
	}
	m.fedInFlightP2P[req.AttemptID] = attempt
	m.stopWg.Add(1)
	ownsProbeSlot = false
	m.authMu.Unlock()

	probeCancel()
	close(probeAttempt.done)

	go m.runFedP2PAttempt(attempt)

	return http.StatusOK, p2p.NegotiateResponse{
		OK:            true,
		ProtoVer:      p2p.ProtoVersion,
		AttemptID:     req.AttemptID,
		ALPN:          p2p.FedALPN,
		Mode:          effectiveMode,
		NATType:       localNATType,
		SameEgress:    sameEgress,
		PunchWindowMS: int(punchTimeout.Milliseconds()),
		Candidates:    localCands,
	}
}

func (m *FedManager) runFedP2PAttempt(attempt *inFlightFedP2PAttempt) {
	defer m.stopWg.Done()

	doneClosed := false
	finishAttempt := func() {
		if !doneClosed {
			doneClosed = true
			close(attempt.done)
		}
	}
	defer finishAttempt()

	var isLAN atomic.Bool
	punchCtx, punchCancel := context.WithCancel(attempt.ctx)
	punchDone := make(chan struct{})
	go func() {
		defer close(punchDone)
		ps, err := p2p.NewPunchSession(p2p.PunchConfig{
			Demux:                     attempt.demux,
			Targets:                   attempt.targets,
			Secret:                    attempt.punchSecret,
			AttemptID:                 attempt.attemptIDRaw,
			IsClient:                  false,
			LANPreferWindow:           p2p.DefaultLANPreferWindow,
			KeepRespondingUntilCancel: true,
		})
		if err != nil {
			return
		}
		if res, err := ps.Run(punchCtx); err == nil && res != nil && res.IsLAN {
			isLAN.Store(true)
		}
	}()

	qConn, err := attempt.qListener.Accept(attempt.ctx)
	punchCancel()
	<-punchDone
	attempt.cancel()
	_ = attempt.qListener.Close()

	if err != nil {
		m.authMu.Lock()
		if cur := m.fedInFlightP2P[attempt.attemptID]; cur == attempt {
			delete(m.fedInFlightP2P, attempt.attemptID)
		}
		m.authMu.Unlock()
		attempt.closeResources()
		return
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	sess := &activeFedP2PSession{
		hostFP:    attempt.hostFP,
		principal: attempt.principal,
		isLAN:     isLAN.Load(),
		qConn:     qConn,
		tr:        attempt.tr,
		demux:     attempt.demux,
		cancel:    sessCancel,
		createdAt: m.now(),
	}

	var replaced *activeFedP2PSession
	m.authMu.Lock()
	if cur := m.fedInFlightP2P[attempt.attemptID]; cur == attempt {
		delete(m.fedInFlightP2P, attempt.attemptID)
	}
	if m.stopped || attempt.aborted || m.fedSessionEpoch != attempt.expectedEpoch || m.store.IsLockdown() || m.store.GetAuthorizedHost(attempt.hostFP) == nil {
		m.authMu.Unlock()
		sess.closeAll("attempt aborted or host revoked")
		return
	}
	replaced = m.fedP2PSessions[attempt.hostFP]
	m.fedP2PSessions[attempt.hostFP] = sess
	m.authMu.Unlock()

	finishAttempt()
	if replaced != nil {
		replaced.closeAll("replaced by newer federation p2p session")
	}

	m.serveFedP2PSession(sessCtx, sess)
}

func (m *FedManager) serveFedP2PSession(sessCtx context.Context, sess *activeFedP2PSession) {
	defer func() {
		m.authMu.Lock()
		if m.fedP2PSessions[sess.hostFP] == sess {
			delete(m.fedP2PSessions, sess.hostFP)
		}
		m.authMu.Unlock()
		sess.closeAll("session ended")
	}()

	trKind := FedTransportP2PWAN
	if sess.isLAN {
		trKind = FedTransportP2PLAN
	}

	for {
		stream, err := sess.qConn.AcceptStream(sessCtx)
		if err != nil {
			return
		}
		fc := &fedStreamConn{
			Conn:      p2p.NewQUICStreamConn(sess.qConn, stream),
			principal: sess.principal,
			transport: trKind,
		}
		// Exclusively enqueue into m.fedChanLn (NEVER mobile RelayManager.chanLn!).
		if !m.fedChanLn.Enqueue(fc) {
			return
		}
	}
}

// --- OutboundFedPool: Short-Connection Relay + P2P Failover + Compile-time SanitizedPayload ---

func (m *FedManager) getOrCreateOutboundPeer(host *PairedHost) *outboundFedPeer {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	if p := m.outboundPeers[host.HostFP]; p != nil {
		return p
	}
	p := &outboundFedPeer{
		hostFP: host.HostFP,
		nodeID: host.NodeID,
	}
	m.outboundPeers[host.HostFP] = p
	return p
}

// reserveOutboundRelaySlot atomically reserves one outbound Relay dial slot under m.authMu
// (counting active open Relay tunnels + in-flight dialingRelayOutbound <= fedMaxRelayOutbound),
// evicting the oldest idle Relay tunnel if needed to strictly protect mobile Free-tier slots (P1-5).
func (m *FedManager) reserveOutboundRelaySlot(excludeFP string) (uint64, error) {
	m.authMu.Lock()
	defer m.authMu.Unlock()

	if m.stopped || m.store.IsLockdown() {
		return 0, &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机联邦已停止或处于急停状态"}
	}
	if m.store.GetAuthorizedHost(excludeFP) == nil {
		return 0, &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "目标主机未配对或已被吊销"}
	}

	type activeItem struct {
		peer     *outboundFedPeer
		lastAct  int64
		inFlight int32
	}
	var active []activeItem
	for fp, p := range m.outboundPeers {
		if fp == excludeFP || p == nil {
			continue
		}
		p.mu.Lock()
		open := p.relaySess != nil && !p.relaySess.IsClosed()
		p.mu.Unlock()
		if open {
			active = append(active, activeItem{
				peer:     p,
				lastAct:  p.lastAppActivity.Load(),
				inFlight: p.inFlightReqs.Load(),
			})
		}
	}

	for len(active)+m.dialingRelayOutbound >= m.fedMaxRelayOutbound {
		victimIdx := -1
		for i, a := range active {
			if a.inFlight > 0 {
				continue
			}
			if victimIdx == -1 || a.lastAct < active[victimIdx].lastAct {
				victimIdx = i
			}
		}
		if victimIdx == -1 {
			return 0, &FedProtoError{HTTPStatus: 503, Code: "relay_quota_busy", Message: "跨机中转并发槽位已满（为保护手机连接名额限流），请稍后重试"}
		}
		victim := active[victimIdx].peer
		victim.mu.Lock()
		if victim.inFlightReqs.Load() == 0 {
			victim.closeRelayLocked()
		}
		victim.mu.Unlock()
		active = append(active[:victimIdx], active[victimIdx+1:]...)
	}

	m.dialingRelayOutbound++
	return m.fedSessionEpoch, nil
}

func (m *FedManager) ensureOutboundRelayTransport(ctx context.Context, peer *outboundFedPeer) (*http.Transport, error) {
	// Fast path: reuse existing open Relay session without acquiring dialMu.
	peer.mu.Lock()
	if peer.relaySess != nil && !peer.relaySess.IsClosed() && peer.relayTr != nil {
		tr := peer.relayTr
		peer.mu.Unlock()
		return tr, nil
	}
	peer.mu.Unlock()

	// Singleflight per-hostFP dial serialization (P1-5).
	peer.dialMu.Lock()
	defer peer.dialMu.Unlock()

	peer.mu.Lock()
	if peer.relaySess != nil && !peer.relaySess.IsClosed() && peer.relayTr != nil {
		tr := peer.relayTr
		peer.mu.Unlock()
		return tr, nil
	}
	peer.closeRelayLocked()
	peer.mu.Unlock()

	dialEpoch, err := m.reserveOutboundRelaySlot(peer.hostFP)
	if err != nil {
		return nil, err
	}
	slotReserved := true
	defer func() {
		if slotReserved {
			m.authMu.Lock()
			if m.dialingRelayOutbound > 0 {
				m.dialingRelayOutbound--
			}
			m.authMu.Unlock()
		}
	}()

	cfg, online := m.currentRelayConfig()
	if !cfg.Enabled || !online {
		return nil, &FedProtoError{HTTPStatus: 503, Code: "relay_offline", Message: "本机中转服务离线"}
	}

	ws, rawConn, connCancel, err := m.dialRelayBridge(ctx, cfg, peer.nodeID, "mux")
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
		InsecureSkipVerify:     true,
		Certificates:           []tls.Certificate{m.id.Cert},
		NextProtos:             []string{ALPNFedMux},
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, verr := relayproto.VerifyPeerSPKI(cs, ALPNFedMux, peer.hostFP)
			return verr
		},
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	_ = tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, fmt.Errorf("联邦 Relay mTLS 握手失败: %w", err)
	}
	_ = tlsConn.SetDeadline(time.Time{})

	sess, err := yamux.Client(tlsConn, relayproto.DefaultYamuxConfig())
	if err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, err
	}

	tr := &http.Transport{
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			return sess.Open()
		},
	}

	// P1-5: Re-verify epoch, authorization, stopped, lockdown, and peer membership under authMu
	// BEFORE publishing to peer so concurrent RevokeHost/SetLockdown/Stop never leaks a zombie tunnel.
	m.authMu.Lock()
	if m.dialingRelayOutbound > 0 {
		m.dialingRelayOutbound--
	}
	slotReserved = false
	valid := !m.stopped &&
		m.fedSessionEpoch == dialEpoch &&
		!m.store.IsLockdown() &&
		m.store.GetAuthorizedHost(peer.hostFP) != nil &&
		m.outboundPeers[peer.hostFP] == peer
	if !valid {
		m.authMu.Unlock()
		tr.CloseIdleConnections()
		_ = sess.Close()
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "握手期间主机授权已变更或服务已停止"}
	}
	peer.mu.Lock()
	peer.relaySess = sess
	peer.relayTLS = tlsConn
	peer.relayWS = ws
	peer.relayTr = tr
	peer.relayCancel = connCancel
	peer.relayCreatedAt = m.now()
	peer.mu.Unlock()
	m.authMu.Unlock()
	return tr, nil
}

// DoFedRequest executes an HTTP request against a paired peer host with P2P-first failover to Relay,
// circuit breaker protection, active inFlight tracking, and RTT measurement.
func (m *FedManager) DoFedRequest(ctx context.Context, hostFP string, req *http.Request) (*http.Response, string, error) {
	if m.store.IsLockdown() {
		return nil, "", &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机全局急停已开启"}
	}
	host := m.store.GetAuthorizedHost(hostFP)
	if host == nil {
		return nil, "", &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "目标主机未配对或已被吊销"}
	}
	if allowed, cooldown := m.cb.Allow(hostFP); !allowed {
		return nil, "", &FedProtoError{HTTPStatus: 503, Code: FedErrCircuitOpen, Message: fmt.Sprintf("目标主机熔断冷却中（剩余 %ds）", cooldown)}
	}

	peer := m.getOrCreateOutboundPeer(host)
	peer.inFlightReqs.Add(1)
	peer.lastAppActivity.Store(m.now().UnixNano())
	released := false
	release := func() {
		if !released {
			released = true
			peer.lastAppActivity.Store(m.now().UnixNano())
			peer.inFlightReqs.Add(-1)
		}
	}

	started := m.now()
	reqClone := req.Clone(ctx)
	if reqClone.URL.Scheme == "" {
		reqClone.URL.Scheme = "http"
	}
	if reqClone.URL.Host == "" {
		reqClone.URL.Host = "fed.iflyterm.internal"
	}

	// 1. Try active P2P QUIC transport first.
	peer.mu.Lock()
	p2pTr := peer.p2pHTTPTr
	p2pIsLAN := peer.p2pIsLAN
	peer.mu.Unlock()

	if p2pTr != nil {
		resp, err := p2pTr.RoundTrip(reqClone)
		if err == nil {
			peer.lastRTTMs.Store(m.now().Sub(started).Milliseconds())
			if resp.StatusCode >= 500 {
				m.cb.RecordFailure(hostFP)
			} else {
				m.cb.RecordSuccess(hostFP)
			}
			trKind := FedTransportP2PWAN
			if p2pIsLAN {
				trKind = FedTransportP2PLAN
			}
			resp.Body = &deferCloseBody{ReadCloser: resp.Body, fn: release}
			return resp, trKind, nil
		}
		// P2P transport failed: tear down dead P2P link, set 60s cooldown, fail over to Relay.
		peer.mu.Lock()
		peer.closeP2PLocked("p2p roundtrip failover")
		peer.p2pCooldownUntil = m.now().Add(m.fedP2PBackoff)
		peer.mu.Unlock()

		// Rebuild request body if GetBody is available for safe failover.
		if req.Body != nil {
			if req.GetBody == nil {
				m.cb.RecordFailure(hostFP)
				release()
				return nil, "", err
			}
			newBody, gerr := req.GetBody()
			if gerr != nil {
				m.cb.RecordFailure(hostFP)
				release()
				return nil, "", gerr
			}
			reqClone = req.Clone(ctx)
			reqClone.Body = newBody
			if reqClone.URL.Scheme == "" {
				reqClone.URL.Scheme = "http"
			}
			if reqClone.URL.Host == "" {
				reqClone.URL.Host = "fed.iflyterm.internal"
			}
		}
	}

	// 2. Fallback / default: on-demand Relay short connection.
	relayTr, err := m.ensureOutboundRelayTransport(ctx, peer)
	if err != nil {
		m.cb.RecordFailure(hostFP)
		release()
		return nil, "", err
	}
	resp, err := relayTr.RoundTrip(reqClone)
	if err != nil {
		// Evict broken Relay session on transport error.
		peer.mu.Lock()
		peer.closeRelayLocked()
		peer.mu.Unlock()
		m.cb.RecordFailure(hostFP)
		release()
		return nil, "", err
	}
	peer.lastRTTMs.Store(m.now().Sub(started).Milliseconds())
	if resp.StatusCode >= 500 {
		m.cb.RecordFailure(hostFP)
	} else {
		m.cb.RecordSuccess(hostFP)
	}
	resp.Body = &deferCloseBody{ReadCloser: resp.Body, fn: release}
	return resp, FedTransportRelay, nil
}

// SendSanitizedMessage sends an outbound cross-host message to hostFP.
// Compile-time privacy guard: accepts ONLY SanitizedPayload produced by EgressPrivacyGateway (§6.1).
func (m *FedManager) SendSanitizedMessage(
	ctx context.Context,
	hostFP string,
	env FedEnvelope,
	payload SanitizedPayload,
	queueIfBusy bool,
) (*FedMessageResponse, string, error) {
	if !payload.IsValid() || payload.Decision() == PrivacyBlock {
		return nil, "", &FedProtoError{HTTPStatus: 422, Code: FedErrPrivacyBlocked, Message: "禁止发送未通过出站脱敏网关的内容"}
	}
	wire := FedMessageRequest{
		Envelope:    env,
		Body:        payload.Text(),
		QueueIfBusy: queueIfBusy,
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://fed.iflyterm.internal/fed/v1/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}

	started := m.now()
	resp, trKind, err := m.DoFedRequest(ctx, hostFP, req)
	if err != nil {
		return nil, trKind, err
	}
	defer resp.Body.Close()

	var out FedMessageResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out)

	if m.audit != nil {
		host := m.store.GetAuthorizedHost(hostFP)
		handle := ""
		if host != nil {
			handle = host.Handle
		}
		fpShort := hostFP
		if len(fpShort) > 8 {
			fpShort = fpShort[:8]
		}
		dec := string(payload.Decision())
		if resp.StatusCode >= 400 {
			dec = "REJECT"
		}
		_ = m.audit.Append(FedAuditEntry{
			TS:                  m.now().UnixMilli(),
			Direction:           "outbound",
			ReqID:               env.ReqID,
			MsgID:               env.MsgID,
			TraceID:             env.TraceID,
			Hop:                 env.HopCount,
			MaxHops:             env.MaxHops,
			PeerKind:            FedPrincipalOwnedHost,
			PeerHostFPShort:     fpShort,
			PeerHandle:          handle,
			Decision:            dec,
			RuleIDs:             payload.RuleIDs(),
			Redactions:          payload.Redactions(),
			PayloadSHA256Prefix: payload.SHA256Prefix(),
			SanitizedPreview:    payload.SanitizedPreview(),
			Transport:           trKind,
			LatencyMs:           m.now().Sub(started).Milliseconds(),
			ErrorCode:           out.ErrorCode,
		})
	}
	if resp.StatusCode >= 400 {
		code := out.ErrorCode
		if code == "" {
			code = fmt.Sprintf("http_%d", resp.StatusCode)
		}
		return &out, trKind, &FedProtoError{HTTPStatus: resp.StatusCode, Code: code, RuleID: out.RuleID, Message: out.Message}
	}
	return &out, trKind, nil
}

// UpgradePeerP2P performs in-band P2P negotiation over the peer's Relay tunnel using p2p.FedALPN,
// punches UDP, dials QUIC mTLS, verifies 1-RTT /_iflyterm/fed/p2p/ping, and atomically switches
// outbound traffic to P2P (allowing the reaper to close Relay within 5s).
func (m *FedManager) UpgradePeerP2P(ctx context.Context, hostFP string) (string, error) {
	if m.store.IsLockdown() {
		return "", &FedProtoError{HTTPStatus: 503, Code: FedErrLockdownActive, Message: "跨机全局急停已开启"}
	}
	host := m.store.GetAuthorizedHost(hostFP)
	if host == nil {
		return "", &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "主机未配对或已被吊销"}
	}
	mode := m.effectiveFedP2PMode()
	if mode == p2p.ModeOff {
		return "", errors.New("p2p disabled")
	}

	peer := m.getOrCreateOutboundPeer(host)
	// P1-5: Guard Relay tunnel against idle reaping during signaling & handshake.
	peer.inFlightReqs.Add(1)
	defer func() {
		peer.lastAppActivity.Store(m.now().UnixNano())
		peer.inFlightReqs.Add(-1)
	}()

	m.authMu.Lock()
	dialEpoch := m.fedSessionEpoch
	m.authMu.Unlock()

	peer.mu.Lock()
	if peer.p2pConn != nil {
		trKind := FedTransportP2PWAN
		if peer.p2pIsLAN {
			trKind = FedTransportP2PLAN
		}
		peer.mu.Unlock()
		return trKind, nil
	}
	if !peer.p2pCooldownUntil.IsZero() && m.now().Before(peer.p2pCooldownUntil) {
		peer.mu.Unlock()
		return "", errors.New("p2p backoff cooldown active")
	}
	peer.mu.Unlock()

	relayTr, err := m.ensureOutboundRelayTransport(ctx, peer)
	if err != nil {
		return "", err
	}

	udpConn, boundIP, err := m.listenFedP2PUDP4()
	if err != nil {
		return "", err
	}
	localPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	localCands := m.collectFedLocalP2PCandidates(localPort, boundIP)
	demux := p2p.NewDemuxPacketConn(udpConn)
	ownsDemux := true
	defer func() {
		if ownsDemux {
			_ = demux.Close()
		}
	}()

	attemptID, err := p2p.GenerateAttemptID()
	if err != nil {
		return "", err
	}
	punchSecretHex, err := p2p.GeneratePunchSecret()
	if err != nil {
		return "", err
	}
	attemptIDRaw, _ := p2p.DecodeAttemptID(attemptID)
	punchSecret, _ := p2p.DecodePunchSecret(punchSecretHex)

	negReq := p2p.NegotiateRequest{
		ProtoVer:    p2p.ProtoVersion,
		AttemptID:   attemptID,
		PunchSecret: punchSecretHex,
		ALPN:        p2p.FedALPN,
		Mode:        mode,
		Candidates:  localCands,
	}
	negBody, _ := json.Marshal(negReq)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+p2p.FedSignalHost+p2p.FedSignalPath, bytes.NewReader(negBody))
	if err != nil {
		return "", err
	}
	httpReq.Host = p2p.FedSignalHost
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := relayTr.RoundTrip(httpReq)
	if err != nil {
		return "", err
	}
	defer httpResp.Body.Close()

	var negResp p2p.NegotiateResponse
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, p2p.MaxNegotiateBodyBytes)).Decode(&negResp); err != nil {
		return "", err
	}
	if !negResp.OK {
		return "", fmt.Errorf("fed p2p negotiate rejected: %s (%s)", negResp.ErrorCode, negResp.Message)
	}
	targets, _, _ := m.filterFedClientTargets(negResp.Candidates, mode)
	if len(targets) == 0 {
		return "", errors.New("fed p2p negotiate returned no usable targets")
	}

	punchDur := time.Duration(negResp.PunchWindowMS) * time.Millisecond
	if punchDur <= 0 || punchDur > time.Duration(p2p.MaxPunchWindowMS)*time.Millisecond {
		punchDur = defaultP2PPunchTimeout
	}
	punchCtx, punchCancel := context.WithTimeout(ctx, punchDur)
	defer punchCancel()

	ps, err := p2p.NewPunchSession(p2p.PunchConfig{
		Demux:           demux,
		Targets:         targets,
		Secret:          punchSecret,
		AttemptID:       attemptIDRaw,
		IsClient:        true,
		LANPreferWindow: p2p.DefaultLANPreferWindow,
	})
	if err != nil {
		return "", err
	}
	punchRes, err := ps.Run(punchCtx)
	if err != nil {
		return "", err
	}

	cliTLS, err := p2p.BuildClientTLSConfigWithALPN(m.id.Cert, p2p.FedALPN, p2p.VerifyPeerSPKI(hostFP))
	if err != nil {
		return "", err
	}
	qTr := &quic.Transport{Conn: demux}
	ownsQTr := true
	defer func() {
		if ownsQTr {
			_ = qTr.Close()
		}
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, 5*time.Second)
	qConn, err := qTr.Dial(dialCtx, punchRes.RemoteAddr, cliTLS, p2p.NewQUICConfig())
	dialCancel()
	if err != nil {
		return "", err
	}

	httpTr := &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			st, serr := qConn.OpenStreamSync(dctx)
			if serr != nil {
				return nil, serr
			}
			return p2p.NewQUICStreamConn(qConn, st), nil
		},
	}

	// Verify 1-RTT HTTP/1.1 ping over newly established QUIC link before switching traffic.
	pingReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p2p.FedSignalHost+p2p.FedPingPath, nil)
	pingReq.Host = p2p.FedSignalHost
	pingResp, err := httpTr.RoundTrip(pingReq)
	if err != nil {
		httpTr.CloseIdleConnections()
		_ = qConn.CloseWithError(0, "ping failed")
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(pingResp.Body, 1024))
	pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		httpTr.CloseIdleConnections()
		_ = qConn.CloseWithError(0, "ping status")
		return "", fmt.Errorf("fed p2p ping failed: HTTP %d", pingResp.StatusCode)
	}

	// P1-5: Re-verify epoch, authorization, stopped, lockdown, and peer membership under authMu
	// BEFORE publishing the new P2P link to prevent zombie leaks on concurrent Revoke/Lockdown/Stop.
	m.authMu.Lock()
	valid := !m.stopped &&
		m.fedSessionEpoch == dialEpoch &&
		!m.store.IsLockdown() &&
		m.store.GetAuthorizedHost(hostFP) != nil &&
		m.outboundPeers[hostFP] == peer
	if !valid {
		m.authMu.Unlock()
		httpTr.CloseIdleConnections()
		_ = qConn.CloseWithError(0, "aborted during handshake")
		return "", &FedProtoError{HTTPStatus: 403, Code: FedErrUnauthorized, Message: "P2P 升级期间主机授权已变更或服务已停止"}
	}
	ownsDemux = false
	ownsQTr = false
	peer.mu.Lock()
	peer.closeP2PLocked("replaced by newer outbound p2p")
	peer.p2pConn = qConn
	peer.p2pQTr = qTr
	peer.p2pDemux = demux
	peer.p2pHTTPTr = httpTr
	peer.p2pIsLAN = punchRes.IsLAN
	peer.p2pEstablishedAt = m.now()
	peer.p2pCooldownUntil = time.Time{}
	peer.mu.Unlock()
	m.authMu.Unlock()

	if punchRes.IsLAN {
		return FedTransportP2PLAN, nil
	}
	return FedTransportP2PWAN, nil
}
