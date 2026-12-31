package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
)

// statusSnapshot is serialized to Kotlin TsnetStatus.
// SECURITY: local_proxy_token is intentionally NEVER included here.
type statusSnapshot struct {
	Epoch         int64  `json:"epoch"`          // active host switch epoch from Android
	Mode          string `json:"mode"`           // tsnet | relay | ""
	State         string `json:"state"`          // stopped | starting | pairing | needs_login | running | pc_offline | revoked | error
	AuthURL       string `json:"auth_url"`       // non-empty when interactive TS login is required
	TailscaleIP   string `json:"tailscale_ip"`   // 100.x.y.z when TS running
	Hostname      string `json:"hostname"`
	ProxyPort     int    `json:"proxy_port"`
	TargetAddr    string `json:"target_addr"`
	TargetHost    string `json:"target_host"`
	Scheme        string `json:"scheme"`
	DialAddr      string `json:"dial_addr"`
	RelayURL      string `json:"relay_url"`
	NodeID        string `json:"node_id"`
	DeviceID      string `json:"device_id"`
	DeviceFP      string `json:"device_fp"`
	PCFP          string `json:"pc_fp"`
	RTTMs         int    `json:"rtt_ms"`
	TransportPath string `json:"transport_path"`            // "" | "relay" | "lan_p2p" | "wan_p2p"
	P2PRTTMs      int64  `json:"p2p_rtt_ms"`                // P2P 1-RTT probe RTT in ms when active, else 0
	P2PNATType    string `json:"p2p_nat_type,omitempty"`    // "" | "cone" | "symmetric" | "unknown"
	P2PSTUNServer string `json:"p2p_stun_server,omitempty"` // winning STUN server host:port when discovered
	P2PMode       string `json:"p2p_mode,omitempty"`        // "" | "auto" | "lan_only" | "off"
	LastError     string `json:"last_error"`
	LastLog       string `json:"last_log"`
}

type relayClientConfig struct {
	StateDir    string
	RelayURL    string
	NodeID      string
	PCFP        string
	RelayToken  string
	DeviceID    string
	P2PMode     p2p.Mode    // optional; defaults to ModeAuto (or IFLYTERM_P2P_MODE)
	STUNServers []string    // optional; defaults to IFLYTERM_P2P_STUN_SERVERS / p2p.DefaultSTUNServers
	OuterTLS    *tls.Config // optional for tests
}

// relayTunnelManager maintains a single-flight mTLS+yamux session to PC via Relay.
type relayTunnelManager struct {
	cfg       relayClientConfig
	id        *relayIdentity
	transport *http.Transport
	gen       uint64
	onStatus  func(gen uint64, fn func(*statusSnapshot))

	ctx    context.Context
	cancel context.CancelFunc

	mu                  sync.Mutex
	sess                *yamux.Session
	tlsConn             *tls.Conn
	outerWS             *websocket.Conn
	connCancel          context.CancelFunc
	sessionEpoch        uint64
	attemptSeq          uint64
	lastAttemptAt       time.Time
	connecting          bool
	probing             bool
	resetBackoffPending bool
	terminalErr         string // non-empty when revoked or hard fatal
	lastErr             string
	lastState           string // running | starting | pc_offline | revoked | error
	stateChanged        chan struct{}
	pokeCh              chan struct{}
	lastPokeAt          time.Time
	lastProxyPokeAt     time.Time
	closed              bool

	// Background LAN/WAN P2P upgrade, drain, and fallback state (protected by mu).
	p2pMode            p2p.Mode
	p2pSTUNServers     []string
	p2pSTUNOpts        p2p.STUNRaceOptions
	p2pTiming          p2pTimings
	p2pConn            *quic.Conn
	p2pTransport       *quic.Transport
	p2pDemux           *p2p.DemuxPacketConn
	p2pPath            p2p.TransportPath
	p2pRTTMs           int64
	p2pNATType         string
	p2pSTUNServer      string
	p2pConnectedAt     time.Time
	p2pUpgradeActive   bool
	p2pUpgradeSeq      uint64
	p2pUpgradeCancel   context.CancelFunc
	p2pDrainCancel     context.CancelFunc
	p2pPCUnsupported   bool
	p2pBackoffUntil    time.Time
	p2pShortLivedCount int
	p2pFailureCount    int
	p2pNetFingerprint   string
	p2pDroppedCh        chan struct{}
	p2pForeground       bool
	p2pBGSince          time.Time
	p2pInDeepBackground bool
	p2pBGTimer          *time.Timer
	p2pBGTimerGen       uint64
	relayStreamTracker  *relayStreamTracker
	relayHTTPTr        *http.Transport
	p2pHTTPTr          *http.Transport

	// Optional dial & P2P overrides for unit tests.
	dialFn                 func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error)
	p2pCollectCandidatesFn func(port int) []p2p.Candidate
	p2pListenUDPFn         func() (net.PacketConn, error)
}

func newRelayTunnelManager(cfg relayClientConfig, id *relayIdentity, tr *http.Transport, gen uint64, onStatus func(uint64, func(*statusSnapshot))) *relayTunnelManager {
	ctx, cancel := context.WithCancel(context.Background())
	timing := defaultP2PTimings()
	fg, bgSince := getDefaultForeground()
	m := &relayTunnelManager{
		cfg:            cfg,
		id:             id,
		transport:      tr,
		gen:            gen,
		onStatus:       onStatus,
		ctx:            ctx,
		cancel:         cancel,
		lastState:      "starting",
		stateChanged:   make(chan struct{}),
		pokeCh:         make(chan struct{}, 1),
		p2pMode:        resolveP2PMode(cfg.P2PMode),
		p2pSTUNServers: resolveSTUNServers(cfg.STUNServers),
		p2pTiming:      timing,
		p2pPath:        p2p.TransportRelay,
		p2pDroppedCh:   make(chan struct{}, 1),
		p2pForeground:  fg,
		p2pBGSince:     bgSince,
	}
	if !fg {
		elapsed := time.Since(bgSince)
		if timing.BackgroundGracePeriod <= 0 || elapsed >= timing.BackgroundGracePeriod {
			m.p2pInDeepBackground = true
		} else {
			rem := timing.BackgroundGracePeriod - elapsed
			m.p2pBGTimerGen++
			tGen := m.p2pBGTimerGen
			m.p2pBGTimer = time.AfterFunc(rem, func() {
				m.onBackgroundGraceExpired(tGen)
			})
		}
	}
	return m
}

func (m *relayTunnelManager) Start() {
	go m.maintainLoop()
}

// UpdateRelayToken hot-updates the in-memory Relay token (e.g. after background auto-renew)
// and wakes maintainLoop immediately whenever the tunnel is not currently running.
func (m *relayTunnelManager) UpdateRelayToken(newToken string) {
	tok := strings.TrimSpace(newToken)
	if tok == "" {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.cfg.RelayToken = tok
	resetFromExpired := false
	if m.lastState != "running" {
		if m.lastState == "token_expired" {
			m.lastState = "starting"
			m.terminalErr = ""
			m.lastErr = ""
			resetFromExpired = true
		}
		m.signalPokeLocked(true)
		m.broadcastStateLocked()
	}
	m.mu.Unlock()
	if resetFromExpired {
		m.notifyStatus(func(s *statusSnapshot) {
			s.State = "starting"
			s.LastError = ""
			s.LastLog = "已更新中转通行证，正在重连..."
		})
	}
}

func (m *relayTunnelManager) Close() {
	m.cancel()
	m.mu.Lock()
	m.closed = true
	sess := m.sess
	tlsConn := m.tlsConn
	outerWS := m.outerWS
	cCancel := m.connCancel
	p2pConn := m.p2pConn
	p2pTr := m.p2pTransport
	p2pDemux := m.p2pDemux
	upCancel := m.p2pUpgradeCancel
	drainCancel := m.p2pDrainCancel
	m.sess = nil
	m.tlsConn = nil
	m.outerWS = nil
	m.connCancel = nil
	m.relayStreamTracker = nil
	m.p2pConn = nil
	m.p2pTransport = nil
	m.p2pDemux = nil
	m.p2pUpgradeCancel = nil
	m.p2pDrainCancel = nil
	m.p2pPath = p2p.TransportRelay
	m.p2pRTTMs = 0
	m.p2pNATType = ""
	m.p2pSTUNServer = ""
	m.p2pBGTimerGen++
	if m.p2pBGTimer != nil {
		m.p2pBGTimer.Stop()
		m.p2pBGTimer = nil
	}
	m.broadcastStateLocked()
	m.mu.Unlock()

	if upCancel != nil {
		upCancel()
	}
	if drainCancel != nil {
		drainCancel()
	}
	if p2pConn != nil {
		_ = p2pConn.CloseWithError(0, "relay manager closed")
	}
	if p2pTr != nil {
		_ = p2pTr.Close()
	}
	if p2pDemux != nil {
		_ = p2pDemux.Close()
	}
	if cCancel != nil {
		cCancel()
	}
	if sess != nil {
		_ = sess.Close()
	}
	if tlsConn != nil {
		_ = tlsConn.Close()
	}
	if outerWS != nil {
		_ = outerWS.CloseNow()
	}
	m.closeAllIdleConnections()
}

func (m *relayTunnelManager) broadcastStateLocked() {
	close(m.stateChanged)
	m.stateChanged = make(chan struct{})
}

func (m *relayTunnelManager) notifyStatus(fn func(*statusSnapshot)) {
	if m.onStatus != nil {
		m.onStatus(m.gen, fn)
	}
}

func (m *relayTunnelManager) signalPokeLocked(resetBackoff bool) {
	if resetBackoff {
		m.resetBackoffPending = true
	}
	select {
	case m.pokeCh <- struct{}{}:
	default:
	}
}

func (m *relayTunnelManager) drainPokeLocked() {
	m.resetBackoffPending = false
	for {
		select {
		case <-m.pokeCh:
		default:
			return
		}
	}
}

func pingSessionWithTimeout(ctx context.Context, sess *yamux.Session, timeout time.Duration) (time.Duration, error) {
	type pingRes struct {
		rtt time.Duration
		err error
	}
	ch := make(chan pingRes, 1)
	go func() {
		rtt, err := sess.Ping()
		ch <- pingRes{rtt: rtt, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.rtt, res.err
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
		return 0, errors.New("yamux ping timeout")
	}
}

// PokeNetwork asynchronously probes the active P2P QUIC or Relay yamux session and triggers fast recovery if stale.
// Never blocks callers (e.g. Android ConnectivityManager callbacks or tunnelExecutor).
func (m *relayTunnelManager) PokeNetwork(reason string) {
	isExplicit := reason != "proxy_error"
	var curFP string
	if isExplicit {
		// Compute interface fingerprint outside m.mu so fingerprint changes (e.g. DHCP IP arrival via
		// onLinkPropertiesChanged shortly after onAvailable) bypass the 1.5s debounce window.
		curFP = currentLANInterfaceFingerprint()
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	now := time.Now()
	sess := m.sess
	tracker := m.relayStreamTracker
	epoch := m.sessionEpoch
	qConn := m.p2pConn
	hasActiveP2P := qConn != nil && qConn.Context().Err() == nil
	hasActiveSess := sess != nil && !sess.IsClosed()
	hasAnyActive := hasActiveP2P || hasActiveSess

	fpChanged := false
	if isExplicit {
		if hasActiveP2P {
			fpChanged = (m.p2pNetFingerprint != "" || curFP != "") && curFP != m.p2pNetFingerprint
		} else {
			fpChanged = curFP != m.p2pNetFingerprint
		}
	}

	if !isExplicit {
		// When no session is active, proxy_error must NOT consume the explicit network poke window
		// or wake maintainLoop (avoiding reconnect storms and preserving immediate onAvailable recovery).
		if !hasAnyActive {
			m.mu.Unlock()
			return
		}
		if now.Sub(m.lastProxyPokeAt) < 1500*time.Millisecond {
			m.mu.Unlock()
			return
		}
		m.lastProxyPokeAt = now
	} else {
		// Trailing/available dedup: throttle non-force explicit pokes within 1.5s ONLY when
		// the local interface fingerprint has not changed.
		if reason != "force" && !fpChanged && now.Sub(m.lastPokeAt) < 1500*time.Millisecond {
			m.mu.Unlock()
			return
		}
		m.lastPokeAt = now
		if reason == "force" || fpChanged {
			m.resetP2PBackoffOnNetworkChangeLocked()
			m.p2pNetFingerprint = curFP
		}
	}

	if hasActiveP2P {
		m.mu.Unlock()
		m.closeAllIdleConnections()
		m.probeOrFallbackP2P(qConn, reason, isExplicit, fpChanged)
		return
	}

	shouldProbe := hasActiveSess && !m.probing
	if shouldProbe {
		m.probing = true
	}
	if !hasActiveSess && isExplicit {
		m.signalPokeLocked(true)
	}
	m.mu.Unlock()

	m.closeAllIdleConnections()

	if shouldProbe {
		go func() {
			defer func() {
				m.mu.Lock()
				m.probing = false
				m.mu.Unlock()
			}()
			rtt, err := pingSessionWithTimeout(m.ctx, sess, 2*time.Second)
			if m.ctx.Err() != nil {
				return
			}
			if err == nil {
				p2pActive := m.hasActiveP2P()
				m.notifyStatus(func(s *statusSnapshot) {
					if !p2pActive && (s.TransportPath == "" || s.TransportPath == string(p2p.TransportRelay)) {
						s.RTTMs = int(rtt.Milliseconds())
					}
				})
				appendDiagLog("relay", fmt.Sprintf("pokeNetwork(%s): tunnel healthy rtt=%dms", reason, rtt.Milliseconds()))
				if isExplicit {
					// Device may have just joined the same Wi-Fi while Relay stayed connected: retry LAN upgrade.
					m.scheduleP2PUpgrade(sess, tracker, epoch)
				}
				return
			}
			appendDiagLog("relay", fmt.Sprintf("pokeNetwork(%s): ping failed (%v), forcing fast reconnect", reason, err))
			m.dropSession(sess)
			m.mu.Lock()
			if !m.closed {
				m.signalPokeLocked(isExplicit)
			}
			m.mu.Unlock()
		}()
	} else if hasActiveSess && isExplicit && (fpChanged || reason == "force") {
		// Another probe was already in flight when DHCP IP arrived: still trigger LAN upgrade immediately.
		m.scheduleP2PUpgrade(sess, tracker, epoch)
	}
}

func (m *relayTunnelManager) dropSession(target *yamux.Session) {
	m.mu.Lock()
	if m.sess != target || target == nil {
		m.mu.Unlock()
		return
	}
	tlsConn := m.tlsConn
	outerWS := m.outerWS
	cCancel := m.connCancel
	m.sess = nil
	m.tlsConn = nil
	m.outerWS = nil
	m.connCancel = nil
	m.relayStreamTracker = nil
	m.mu.Unlock()

	if cCancel != nil {
		cCancel()
	}
	_ = target.Close()
	if tlsConn != nil {
		_ = tlsConn.Close()
	}
	if outerWS != nil {
		_ = outerWS.CloseNow()
	}
	m.closeAllIdleConnections()
}

// OpenStream returns a multiplexed stream over the active P2P QUIC session (preferred)
// or mTLS+yamux Relay session, using single-flight waiting (up to min(ctx deadline, 6s))
// with instant wakeup on deterministic failures (revoked / pc_offline / error).
func (m *relayTunnelManager) OpenStream(ctx context.Context) (net.Conn, error) {
	waitDeadline := time.Now().Add(6 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(waitDeadline) {
		waitDeadline = dl
	}

	pokedOnce := false
	var waitFromAttempt uint64

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("relay tunnel stopped")
		}
		if m.p2pConn != nil && m.p2pConn.Context().Err() == nil {
			qConn := m.p2pConn
			m.mu.Unlock()

			openCtx, openCancel := context.WithDeadline(ctx, waitDeadline)
			stream, err := qConn.OpenStreamSync(openCtx)
			openCancel()
			if err == nil {
				return p2p.NewQUICStreamConn(qConn, stream), nil
			}
			// Caller canceled its own request: preserve healthy QUIC connection.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// QUIC stream open failed: drop P2P and immediately fall back to Relay.
			m.handleP2PDisconnected(qConn, "open_stream_error", true)
			if time.Now().After(waitDeadline) {
				return nil, err
			}
			continue
		}
		if m.sess != nil && !m.sess.IsClosed() {
			s := m.sess
			tracker := m.relayStreamTracker
			m.mu.Unlock()
			stream, err := s.OpenStream()
			if err == nil {
				return tracker.Wrap(stream), nil
			}
			// Session broke mid-open: drop it and wait at most ONE reconnect cycle if time permits.
			m.dropSession(s)
			if pokedOnce || time.Now().After(waitDeadline) || ctx.Err() != nil {
				return nil, err
			}
			m.mu.Lock()
			waitFromAttempt = m.attemptSeq
			m.signalPokeLocked(false)
			m.mu.Unlock()
			pokedOnce = true
			continue
		}
		if m.lastState == "revoked" || m.lastState == "token_expired" || m.lastState == "not_bound" || m.lastState == "unbound" {
			errMsg := m.terminalErr
			if errMsg == "" {
				switch m.lastState {
				case "token_expired":
					errMsg = "官方中转通行证已过期，请刷新或重新登录"
				case "not_bound", "unbound":
					errMsg = "该主机当前未绑定到您的中转账号，请在电脑端重新配对"
				default:
					errMsg = "此设备已被电脑吊销，请重新配对"
				}
			}
			m.mu.Unlock()
			return nil, errors.New(errMsg)
		}
		// Fast-fail without spin-looping if we already waited for one fresh attempt,
		// or if a failed attempt completed within the 3s cooldown window.
		if !m.connecting && (m.lastState == "pc_offline" || m.lastState == "error") {
			recentlyFailed := m.attemptSeq > 0 && !m.lastAttemptAt.IsZero() && time.Since(m.lastAttemptAt) < 3*time.Second
			if (pokedOnce && m.attemptSeq > waitFromAttempt) || (!pokedOnce && recentlyFailed) {
				errMsg := m.lastErr
				if errMsg == "" {
					if m.lastState == "pc_offline" {
						errMsg = "中转已连接，但目标电脑当前离线"
					} else {
						errMsg = "中转连接异常"
					}
				}
				m.mu.Unlock()
				return nil, errors.New(errMsg)
			}
		}
		if !pokedOnce {
			waitFromAttempt = m.attemptSeq
			pokedOnce = true
			if !m.connecting {
				m.signalPokeLocked(false)
			}
		}
		ch := m.stateChanged
		m.mu.Unlock()

		rem := time.Until(waitDeadline)
		if rem <= 0 {
			return nil, errors.New("等待中转加密隧道就绪超时")
		}
		timer := time.NewTimer(rem)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
			return nil, errors.New("等待中转加密隧道就绪超时")
		case <-ch:
			timer.Stop()
		}
	}
}

func (m *relayTunnelManager) maintainLoop() {
	backoff := 1 * time.Second
	for {
		if m.ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		m.connecting = true
		dial := m.dialFn
		usedTok := m.cfg.RelayToken
		m.mu.Unlock()

		if dial == nil {
			dial = m.dialMuxSession
		}
		sess, tlsConn, outerWS, connCancel, errCode, err := dial()
		if m.ctx.Err() != nil {
			if connCancel != nil {
				connCancel()
			}
			if sess != nil {
				_ = sess.Close()
			}
			if tlsConn != nil {
				_ = tlsConn.Close()
			}
			if outerWS != nil {
				_ = outerWS.CloseNow()
			}
			return
		}

		if err != nil {
			m.mu.Lock()
			// If a newer RelayToken arrived mid-dial while old token failed with token_expired,
			// retry immediately with 0-sleep instead of parking 60s.
			if errCode == "token_expired" && m.cfg.RelayToken != usedTok {
				m.connecting = false
				m.lastState = "starting"
				m.terminalErr = ""
				m.lastErr = ""
				m.broadcastStateLocked()
				m.mu.Unlock()
				backoff = 1 * time.Second
				continue
			}
			m.connecting = false
			m.attemptSeq++
			m.lastAttemptAt = time.Now()
			m.lastErr = err.Error()
			switch errCode {
			case "revoked", "token_expired", "not_bound", "unbound":
				m.lastState = errCode
				m.terminalErr = err.Error()
			case "pc_offline":
				m.lastState = "pc_offline"
			default:
				m.lastState = "error"
			}
			stateCopy := m.lastState
			m.broadcastStateLocked()
			m.mu.Unlock()

			safeErr := redactTsnetText(err.Error())
			m.notifyStatus(func(s *statusSnapshot) {
				s.State = stateCopy
				s.LastError = safeErr
				s.LastLog = safeErr
			})
			appendDiagLog("relay", fmt.Sprintf("connect failed (%s): %v", errCode, err))

			// Stop aggressive retries on terminal auth/binding errors; wait for poke/token refresh.
			waitDur := backoff
			if errCode == "revoked" || errCode == "token_expired" || errCode == "not_bound" || errCode == "unbound" {
				waitDur = 60 * time.Second
			} else if errCode == "pc_offline" {
				if waitDur < 3*time.Second {
					waitDur = 3 * time.Second
				}
				if waitDur > 15*time.Second {
					waitDur = 15 * time.Second
				}
			} else {
				backoff *= 2
				if backoff > 20*time.Second {
					backoff = 20 * time.Second
				}
			}
			select {
			case <-m.ctx.Done():
				return
			case <-m.pokeCh:
				m.mu.Lock()
				reset := m.resetBackoffPending
				m.resetBackoffPending = false
				m.mu.Unlock()
				if reset {
					backoff = 1 * time.Second
				}
			case <-time.After(waitDur):
			}
			continue
		}

		// Connected! Clear stale Relay HTTP keep-alive conns & broadcast session ready.
		m.closeRelayIdleConnections()
		tracker := newRelayStreamTracker()
		m.mu.Lock()
		m.connecting = false
		m.attemptSeq++
		m.lastAttemptAt = time.Now()
		m.sess = sess
		m.tlsConn = tlsConn
		m.outerWS = outerWS
		m.connCancel = connCancel
		m.relayStreamTracker = tracker
		m.sessionEpoch++
		epoch := m.sessionEpoch
		m.lastState = "running"
		m.terminalErr = ""
		m.lastErr = ""
		m.p2pPCUnsupported = false
		if !m.hasActiveP2PLocked() {
			m.p2pPath = p2p.TransportRelay
			m.p2pRTTMs = 0
			m.p2pNATType = ""
			m.p2pSTUNServer = ""
		}
		m.drainPokeLocked()
		m.broadcastStateLocked()
		m.mu.Unlock()

		rttMs := 0
		if rtt, perr := pingSessionWithTimeout(m.ctx, sess, 3*time.Second); perr == nil {
			rttMs = int(rtt.Milliseconds())
		}
		if m.ctx.Err() != nil {
			m.dropSession(sess)
			return
		}
		p2pActive := m.hasActiveP2P()
		curP2PMode := string(m.P2PMode())
		m.notifyStatus(func(s *statusSnapshot) {
			s.State = "running"
			s.LastError = ""
			s.P2PMode = curP2PMode
			if !p2pActive && s.TransportPath != string(p2p.TransportLANP2P) && s.TransportPath != string(p2p.TransportWANP2P) {
				s.RTTMs = rttMs
				s.TransportPath = string(p2p.TransportRelay)
				s.P2PRTTMs = 0
				s.P2PNATType = ""
				s.P2PSTUNServer = ""
				s.LastLog = fmt.Sprintf("E2EE 加密隧道已就绪 (RTT %dms)", rttMs)
			}
		})
		appendDiagLog("relay", fmt.Sprintf("mTLS+yamux session established (rtt=%dms)", rttMs))
		backoff = 1 * time.Second

		// Trigger background DERP-style LAN P2P upgrade without blocking first-screen traffic.
		m.scheduleP2PUpgrade(sess, tracker, epoch)

		// Wait until session closes or manager stops.
		select {
		case <-m.ctx.Done():
			m.dropSession(sess)
			return
		case <-sess.CloseChan():
			m.dropSession(sess)
			if m.ctx.Err() != nil {
				return
			}
			// P2P_ONLY guard: when Relay was drained & closed after promoting QUIC P2P,
			// block on P2P lifecycle and NEVER reconnect Relay until P2P actually drops.
			if m.hasActiveP2P() {
				m.waitP2POnly()
				if m.ctx.Err() != nil {
					return
				}
				m.mu.Lock()
				m.drainPokeLocked()
				m.mu.Unlock()
				backoff = 1 * time.Second
				appendDiagLog("relay", "P2P_ONLY ended; reconnecting relay immediately")
				continue
			}

			m.mu.Lock()
			m.drainPokeLocked()
			m.mu.Unlock()
			m.closeRelayIdleConnections()
			m.notifyStatus(func(s *statusSnapshot) {
				s.TransportPath = string(p2p.TransportRelay)
				s.P2PRTTMs = 0
				s.P2PNATType = ""
				s.P2PSTUNServer = ""
				if s.State == "running" {
					s.State = "starting"
					s.LastLog = "中转隧道断开，正在自动重连..."
				}
			})
			appendDiagLog("relay", "session closed; reconnecting")
		}
	}
}

func (m *relayTunnelManager) dialMuxSession() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	ws, rawConn, connCancel, errCode, err := dialRelayDataSocket(m.ctx, cfg.StateDir, cfg.RelayURL, cfg.RelayToken, cfg.NodeID, "mux", cfg.OuterTLS)
	if err != nil {
		return nil, nil, nil, nil, errCode, err
	}

	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		Certificates:       []tls.Certificate{m.id.Cert},
		NextProtos:         []string{relayALPNMux},
		VerifyConnection: func(cs tls.ConnectionState) error {
			return relayVerifyPeerSPKI(cs, relayALPNMux, m.cfg.PCFP)
		},
	})
	hsCtx, hsCancel := context.WithTimeout(m.ctx, 10*time.Second)
	err = tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		// Distinguish PC certificate rejection (revoked/unauthorized) from generic network failure.
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "bad certificate") || strings.Contains(low, "certificate required") || strings.Contains(low, "access denied") || strings.Contains(low, "handshake failure") {
			return nil, nil, nil, nil, "revoked", errors.New("此设备未授权或已被电脑吊销，请重新配对")
		}
		return nil, nil, nil, nil, "tls_error", err
	}

	trackedConn := &errTrackConn{Conn: tlsConn}
	sess, err := yamux.Client(trackedConn, relayDefaultYamuxConfig())
	if err != nil {
		connCancel()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, nil, nil, "yamux_error", err
	}
	// TLS 1.3 client Handshake() returns before reading server's post-client-cert Alert.
	// Confirm PC accepted our client certificate via immediate yamux Ping (5s timeout),
	// inspecting the underlying TLS Read error so plain network EOF is NEVER misclassified as revoked.
	pingDone := make(chan error, 1)
	go func() {
		_, perr := sess.Ping()
		pingDone <- perr
	}()
	select {
	case perr := <-pingDone:
		if perr != nil {
			connCancel()
			_ = sess.Close()
			_ = tlsConn.Close()
			_ = ws.CloseNow()
			underlying := trackedConn.firstReadErr()
			if isTLSRevokeError(underlying) || isTLSRevokeError(perr) {
				return nil, nil, nil, nil, "revoked", errors.New("此设备未授权或已被电脑吊销，请重新配对")
			}
			if underlying != nil {
				return nil, nil, nil, nil, "ping_error", underlying
			}
			return nil, nil, nil, nil, "ping_error", perr
		}
	case <-time.After(5 * time.Second):
		connCancel()
		_ = sess.Close()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, nil, nil, "ping_timeout", errors.New("等待电脑端确认加密隧道超时")
	case <-m.ctx.Done():
		connCancel()
		_ = sess.Close()
		_ = tlsConn.Close()
		_ = ws.CloseNow()
		return nil, nil, nil, nil, "canceled", m.ctx.Err()
	}
	return sess, tlsConn, ws, connCancel, "", nil
}

// errTrackConn wraps tls.Conn to preserve the real underlying TLS Alert error before yamux collapses it into ErrSessionShutdown.
type errTrackConn struct {
	net.Conn
	readErr atomic.Value // stores errorBox
}

type errorBox struct {
	err error
}

func (c *errTrackConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.readErr.CompareAndSwap(nil, errorBox{err: err})
	}
	return n, err
}

func (c *errTrackConn) firstReadErr() error {
	if v := c.readErr.Load(); v != nil {
		return v.(errorBox).err
	}
	return nil
}

func isTLSRevokeError(err error) bool {
	if err == nil {
		return false
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "bad certificate") ||
		strings.Contains(low, "certificate required") ||
		strings.Contains(low, "access denied") ||
		strings.Contains(low, "handshake failure")
}

func dialRelayDataSocket(parentCtx context.Context, stateDir, relayURL, relayToken, nodeID, purpose string, outerTLS *tls.Config) (*websocket.Conn, net.Conn, context.CancelFunc, string, error) {
	// Fast-fail locally when an ift1 passport is invalid, non-official, wrong scope, or expired.
	if relayIsPassportToken(relayToken) {
		if !relayAllowPassportTarget(relayURL, stateDir) {
			return nil, nil, nil, "invalid_relay_url", errors.New("官方通行证仅允许用于官方中转节点，已阻止向非官方地址发送凭证")
		}
		fp, perr := relayParseFullPassport(relayToken)
		if perr != nil {
			return nil, nil, nil, "token_expired", errors.New("中转通行证无效，请重新登录")
		}
		if purpose == "mux" && fp.Payload.Scope != "full" {
			return nil, nil, nil, "token_expired", errors.New("中转通行证权限不足，请重新登录")
		}
		nowSec := time.Now().Unix()
		if fp.Payload.IAT <= 0 || fp.Payload.IAT > nowSec+relayClockSkewSec {
			return nil, nil, nil, "token_expired", errors.New("中转通行证签发时间异常，请检查本机时钟或重新登录")
		}
		if nowSec >= fp.Payload.EXP {
			return nil, nil, nil, "token_expired", errors.New("官方中转通行证已过期，请刷新或重新登录")
		}
	}
	wsURL, urlPath, err := relayBuildConnectURL(relayURL, purpose)
	if err != nil {
		return nil, nil, nil, "bad_url", err
	}
	canonHost, err := relayCanonicalHostFromURL(wsURL)
	if err != nil {
		return nil, nil, nil, "bad_url", err
	}
	hdr := make(http.Header)
	if err := relaySignEdgeHeaders(hdr, relayToken, canonHost, http.MethodGet, urlPath, nodeID, "purpose="+purpose, time.Now()); err != nil {
		return nil, nil, nil, "sign_err", err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if outerTLS != nil {
		tr.TLSClientConfig = outerTLS.Clone()
	}
	opts := &websocket.DialOptions{
		HTTPHeader: hdr,
		HTTPClient: &http.Client{
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		CompressionMode: websocket.CompressionDisabled,
	}

	dialCtx, dialCancel := context.WithTimeout(parentCtx, 10*time.Second)
	ws, resp, err := websocket.Dial(dialCtx, wsURL, opts)
	dialCancel()
	if err != nil {
		tr.CloseIdleConnections()
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, nil, nil, "edge_auth", errors.New("中转服务器拒绝连接（请检查中转地址或通行证状态）")
		}
		return nil, nil, nil, "dial_error", err
	}

	ws.SetReadLimit(relayMaxControlRead)
	rctx, rcancel := context.WithTimeout(parentCtx, 10*time.Second)
	_, raw, rerr := ws.Read(rctx)
	rcancel()
	if rerr != nil {
		_ = ws.CloseNow()
		switch websocket.CloseStatus(rerr) {
		case 4004:
			return nil, nil, nil, "pc_offline", errors.New("目标电脑当前离线")
		case 4010:
			return nil, nil, nil, "unbound", errors.New("该主机已被解绑，请在电脑重新执行配对")
		case 4011:
			return nil, nil, nil, "token_expired", errors.New("官方中转通行证已过期，请刷新或重新登录")
		case 4012:
			return nil, nil, nil, "not_bound", errors.New("该主机未绑定到当前账号，请在电脑重新配对")
		}
		return nil, nil, nil, "wait_ready", rerr
	}
	var msg relayControlMsg
	if json.Unmarshal(raw, &msg) != nil {
		_ = ws.CloseNow()
		return nil, nil, nil, "bad_ctrl", errors.New("中转协议响应异常")
	}
	if msg.Type == "error" {
		_ = ws.CloseNow()
		switch msg.Code {
		case "pc_offline", "pc_timeout":
			return nil, nil, nil, "pc_offline", errors.New("目标电脑当前离线，请确认电脑已启动 iFlyTerm")
		case "busy":
			return nil, nil, nil, "busy", errors.New("中转服务器当前会话数已满，请稍后重试")
		case "not_bound":
			return nil, nil, nil, "not_bound", errors.New("该主机未绑定到当前账号，请在电脑重新配对")
		case "unbound":
			return nil, nil, nil, "unbound", errors.New("该主机已被解绑，请在电脑重新配对")
		case "token_expired":
			return nil, nil, nil, "token_expired", errors.New("官方中转通行证已过期，请刷新或重新登录")
		default:
			return nil, nil, nil, msg.Code, fmt.Errorf("中转返回错误: %s", msg.Code)
		}
	}
	if msg.Type != "ready" {
		_ = ws.CloseNow()
		return nil, nil, nil, "bad_ctrl", fmt.Errorf("未收到 ready 帧: %s", msg.Type)
	}

	ws.SetReadLimit(relayMaxDataRead)
	// Long-lived session context (NEVER dialCtx!).
	connCtx, connCancel := context.WithCancel(parentCtx)
	rawConn := newRelayChunkedConn(websocket.NetConn(connCtx, ws, websocket.MessageBinary), relayWriteChunkSize)
	return ws, rawConn, connCancel, "", nil
}

// performRelayPair executes one-time E2EE public-key pairing over ALPN tailterm-pair/1 without holding bridgeMu.
func performRelayPair(ctx context.Context, stateDir, relayURL, relayToken, nodeID, expectedPCFP, pairCode, devName, devModel, appVer string, needPassport bool, outerTLS *tls.Config) (relayPairResp, error) {
	id, err := loadOrCreateDeviceIdentity(stateDir)
	if err != nil {
		return relayPairResp{}, fmt.Errorf("加载设备身份失败: %w", err)
	}
	ws, rawConn, connCancel, _, err := dialRelayDataSocket(ctx, stateDir, relayURL, relayToken, nodeID, "pair", outerTLS)
	if err != nil {
		return relayPairResp{}, err
	}
	defer func() {
		connCancel()
		_ = ws.CloseNow()
	}()

	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		ClientSessionCache: nil,
		Certificates:       []tls.Certificate{id.Cert},
		NextProtos:         []string{relayALPNPair},
		VerifyConnection: func(cs tls.ConnectionState) error {
			return relayVerifyPeerSPKI(cs, relayALPNPair, expectedPCFP)
		},
	})
	defer tlsConn.Close()

	_ = tlsConn.SetDeadline(time.Now().Add(12 * time.Second))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return relayPairResp{}, fmt.Errorf("安全握手失败: %w", err)
	}
	_ = tlsConn.SetDeadline(time.Time{})

	cs := tlsConn.ConnectionState()
	cb, err := cs.ExportKeyingMaterial(relayPairCBLabel, nil, 32)
	if err != nil {
		return relayPairResp{}, fmt.Errorf("导出信道绑定密钥失败: %w", err)
	}
	proof, err := relayComputePairProof(pairCode, cb, expectedPCFP, id.SPKIFP)
	if err != nil {
		return relayPairResp{}, fmt.Errorf("计算配对证明失败: %w", err)
	}

	req := relayPairReq{
		Version:      1,
		Proof:        proof,
		DeviceName:   relaySanitizeMeta(devName, 64),
		DeviceModel:  relaySanitizeMeta(devModel, 64),
		AppVersion:   relaySanitizeMeta(appVer, 32),
		NeedPassport: needPassport,
	}
	_ = tlsConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := relayWriteLenJSON(tlsConn, req, relayMaxPairFrame); err != nil {
		return relayPairResp{}, fmt.Errorf("发送配对请求失败: %w", err)
	}
	// Separate 15s read deadline for PairResp to cover PC-side delegate-mobile RTT.
	_ = tlsConn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var resp relayPairResp
	if err := relayReadLenJSON(tlsConn, &resp, relayMaxPairFrame); err != nil {
		return relayPairResp{}, fmt.Errorf("读取配对响应失败: %w", err)
	}
	resp.PCName = relaySanitizeMeta(resp.PCName, 64)
	if !resp.OK {
		msg := resp.Message
		if msg == "" {
			msg = resp.ErrorCode
		}
		return resp, fmt.Errorf("配对被电脑拒绝: %s", msg)
	}
	return resp, nil
}
