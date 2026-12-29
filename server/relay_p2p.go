package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/kegechen/iflyterm/p2p"
	"github.com/quic-go/quic-go"
)

const (
	defaultP2PMaxTotal       = 8
	defaultP2PMaxInFlight    = 4
	defaultP2PCooldown       = 5 * time.Second
	defaultP2PPunchTimeout   = time.Duration(p2p.DefaultPunchWindowMS) * time.Millisecond
	defaultP2PLANCandLimit   = 4
	p2pSignalNamespacePrefix = "/_iflyterm/"
)

type activeP2PSession struct {
	deviceID  string
	deviceFP  string
	qConn     *quic.Conn
	tr        *quic.Transport
	demux     *p2p.DemuxPacketConn
	cancel    context.CancelFunc
	createdAt time.Time
	closeOnce sync.Once
}

func (s *activeP2PSession) closeAll(reason string) {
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

type inFlightP2PAttempt struct {
	attemptID     string
	attemptIDRaw  [16]byte
	punchSecret   []byte
	deviceFP      string
	deviceID      string
	expectedEpoch uint64
	targets       []p2p.PunchTarget
	demux         *p2p.DemuxPacketConn
	tr            *quic.Transport
	qListener     *quic.Listener
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	aborted       bool
	createdAt     time.Time
}

func (a *inFlightP2PAttempt) abortAndWait() {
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

func (a *inFlightP2PAttempt) closeResources() {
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

// P2PStats returns the current count of active P2P QUIC sessions and in-flight punch attempts.
func (m *RelayManager) P2PStats() (active int, inFlight int) {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return len(m.activeP2PSessions), len(m.inFlightP2P)
}

func (m *RelayManager) effectiveP2PMode() p2p.Mode {
	m.authMu.Lock()
	ov := m.p2pModeOverride
	m.authMu.Unlock()
	if ov.Valid() {
		return ov
	}
	if env := strings.TrimSpace(os.Getenv("IFLYTERM_P2P_MODE")); env != "" {
		if mode, ok := p2p.ParseMode(env); ok {
			return mode
		}
	}
	return p2p.ModeAuto
}

func (m *RelayManager) collectLocalP2PCandidates(localPort int) []p2p.Candidate {
	if m.p2pLocalCandsFn != nil {
		return m.p2pLocalCandsFn(localPort)
	}
	return p2p.CollectLocalLANCandidates(localPort, defaultP2PLANCandLimit)
}

func (m *RelayManager) filterClientP2PTargets(cands []p2p.Candidate) []p2p.PunchTarget {
	if m.p2pFilterTgtFn != nil {
		return m.p2pFilterTgtFn(cands)
	}
	var lanOnly []p2p.Candidate
	for _, c := range cands {
		if strings.EqualFold(strings.TrimSpace(c.Type), p2p.CandidateLAN) {
			lanOnly = append(lanOnly, c)
		}
	}
	return p2p.TargetsFromCandidates(lanOnly)
}

// wrapRelayP2PSignalHandler wraps relayHTTP.Handler (and NEVER the shared local/Tailscale/LAN srv)
// so /_iflyterm/p2p/* signaling endpoints are physically unreachable on non-relay listeners.
func wrapRelayP2PSignalHandler(relayMgr *RelayManager, next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := ""
		if r.URL != nil {
			rawPath = r.URL.Path
		}
		cleaned := path.Clean(rawPath)
		inNamespace := rawPath == p2p.SignalPath ||
			rawPath == p2p.PingPath ||
			rawPath == "/_iflyterm" ||
			strings.HasPrefix(rawPath, p2pSignalNamespacePrefix) ||
			cleaned == "/_iflyterm" ||
			strings.HasPrefix(cleaned, p2pSignalNamespacePrefix)
		if !inNamespace {
			next.ServeHTTP(w, r)
			return
		}

		// Block percent-encoded path obfuscation or non-exact paths within /_iflyterm/.
		if r.URL != nil && r.URL.RawPath != "" && r.URL.RawPath != rawPath {
			http.NotFound(w, r)
			return
		}

		switch rawPath {
		case p2p.SignalPath:
			handleRelayP2PNegotiate(relayMgr, w, r)
		case p2p.PingPath:
			handleRelayP2PPing(relayMgr, w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func validateP2PSignalRequest(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) (RelayAuthContext, bool) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")

	if relayMgr == nil {
		http.Error(w, "Forbidden: relay manager unavailable", http.StatusForbidden)
		return RelayAuthContext{}, false
	}
	auth, ok := RelayAuthFromContext(r.Context())
	if !ok || auth.DeviceFP == "" || !relayMgr.IsDeviceAuthorized(auth.DeviceFP) {
		http.Error(w, "Forbidden: unauthorized relay device", http.StatusForbidden)
		return RelayAuthContext{}, false
	}
	if r.Host != p2p.SignalHost {
		http.Error(w, "Forbidden: invalid signal host", http.StatusForbidden)
		return RelayAuthContext{}, false
	}
	if len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Sec-Fetch-Site")) > 0 {
		http.Error(w, "Forbidden: browser headers not permitted", http.StatusForbidden)
		return RelayAuthContext{}, false
	}
	return auth, true
}

func writeP2PJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func handleRelayP2PPing(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	auth, ok := validateP2PSignalRequest(relayMgr, w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != RelayTransportP2P {
		http.Error(w, "Forbidden: ping requires p2p transport", http.StatusForbidden)
		return
	}
	writeP2PJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"transport": RelayTransportP2P,
	})
}

func handleRelayP2PNegotiate(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	auth, ok := validateP2PSignalRequest(relayMgr, w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != RelayTransportRelay {
		writeP2PJSON(w, http.StatusConflict, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.ALPN,
			ErrorCode: "already_p2p",
			Message:   "negotiate is only permitted over relay transport",
		})
		return
	}

	if relayMgr.effectiveP2PMode() == p2p.ModeOff {
		writeP2PJSON(w, http.StatusOK, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.ALPN,
			ErrorCode: "disabled",
			Message:   "p2p disabled on server",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, p2p.MaxNegotiateBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeP2PJSON(w, http.StatusRequestEntityTooLarge, p2p.NegotiateResponse{
				OK:        false,
				ProtoVer:  p2p.ProtoVersion,
				ALPN:      p2p.ALPN,
				ErrorCode: "payload_too_large",
				Message:   "negotiate body exceeds 4096 bytes",
			})
			return
		}
		writeP2PJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.ALPN,
			ErrorCode: "bad_request",
			Message:   "failed to read negotiate body",
		})
		return
	}

	var req p2p.NegotiateRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil {
		writeP2PJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.ALPN,
			ErrorCode: "bad_request",
			Message:   "invalid negotiate JSON",
		})
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeP2PJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			ALPN:      p2p.ALPN,
			ErrorCode: "bad_request",
			Message:   "unexpected trailing data in negotiate body",
		})
		return
	}
	if err := p2p.ValidateNegotiateRequest(&req); err != nil {
		writeP2PJSON(w, http.StatusBadRequest, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			AttemptID: req.AttemptID,
			ALPN:      p2p.ALPN,
			ErrorCode: "bad_request",
			Message:   err.Error(),
		})
		return
	}

	status, resp := relayMgr.handleP2PNegotiate(auth.DeviceFP, auth.DeviceID, &req)
	writeP2PJSON(w, status, resp)
}

func (m *RelayManager) handleP2PNegotiate(deviceFP, deviceID string, req *p2p.NegotiateRequest) (int, p2p.NegotiateResponse) {
	failResp := func(status int, code, msg string) (int, p2p.NegotiateResponse) {
		return status, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			AttemptID: req.AttemptID,
			ALPN:      p2p.ALPN,
			ErrorCode: code,
			Message:   msg,
		}
	}

	attemptIDRaw, err := p2p.DecodeAttemptID(req.AttemptID)
	if err != nil {
		return failResp(http.StatusBadRequest, "bad_request", err.Error())
	}
	punchSecret, err := p2p.DecodePunchSecret(req.PunchSecret)
	if err != nil {
		return failResp(http.StatusBadRequest, "bad_request", err.Error())
	}

	targets := m.filterClientP2PTargets(req.Candidates)
	if len(targets) == 0 {
		return failResp(http.StatusOK, "no_candidates", "no valid LAN IPv4 candidates from client")
	}

	// Fast pre-check under authMu before allocating any OS UDP socket.
	now := m.now()
	m.authMu.Lock()
	if m.stopped {
		m.authMu.Unlock()
		return failResp(http.StatusOK, "disabled", "relay manager stopped")
	}
	if m.isAuthorizedLocked(deviceFP) == nil {
		m.authMu.Unlock()
		return failResp(http.StatusForbidden, "unauthorized", "device not authorized or revoked")
	}
	if m.p2pCooldown > 0 {
		if last := m.p2pLastNegotiate[deviceFP]; !last.IsZero() && now.Sub(last) < m.p2pCooldown {
			m.authMu.Unlock()
			return failResp(http.StatusTooManyRequests, "rate_limited", "negotiate cooldown active")
		}
	}
	if _, dup := m.inFlightP2P[req.AttemptID]; dup {
		m.authMu.Unlock()
		return failResp(http.StatusBadRequest, "duplicate_attempt", "attempt_id already in flight")
	}
	if len(m.inFlightP2P) >= m.p2pMaxInFlight {
		m.authMu.Unlock()
		return failResp(http.StatusOK, "busy", "too many concurrent p2p punch attempts")
	}
	if _, hasExisting := m.activeP2PSessions[deviceFP]; !hasExisting && len(m.activeP2PSessions) >= m.p2pMaxTotal {
		m.authMu.Unlock()
		return failResp(http.StatusOK, "busy", "p2p session capacity reached")
	}
	m.authMu.Unlock()

	if m.id == nil {
		return failResp(http.StatusInternalServerError, "tls_error", "pc identity unavailable")
	}

	bindAddr := &net.UDPAddr{IP: net.IPv4zero, Port: 0}
	if m.p2pBindIP != "" {
		if ip := net.ParseIP(m.p2pBindIP); ip != nil {
			bindAddr.IP = ip
		}
	}
	udpConn, err := net.ListenUDP("udp4", bindAddr)
	if err != nil {
		return failResp(http.StatusOK, "socket_error", "failed to bind temporary UDP socket")
	}
	ownsUDP := true
	defer func() {
		if ownsUDP {
			_ = udpConn.Close()
		}
	}()

	localPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	localCands := m.collectLocalP2PCandidates(localPort)
	if len(localCands) == 0 {
		return failResp(http.StatusOK, "no_candidates", "no usable local LAN IPv4 candidates on server")
	}

	verifyPeer := func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
		if err := p2p.VerifyPeerSPKI(deviceFP)(rawCerts, verifiedChains); err != nil {
			return err
		}
		if !m.IsDeviceAuthorized(deviceFP) {
			return errors.New("p2p: device revoked or not authorized")
		}
		return nil
	}
	tlsCfg, err := p2p.BuildServerTLSConfig(m.id.Cert, verifyPeer)
	if err != nil {
		return failResp(http.StatusInternalServerError, "tls_error", "failed to build p2p server TLS config")
	}

	ownsUDP = false
	demux := p2p.NewDemuxPacketConn(udpConn)
	tr := &quic.Transport{Conn: demux}
	qListener, err := tr.Listen(tlsCfg, p2p.NewQUICConfig())
	if err != nil {
		_ = tr.Close()
		_ = demux.Close()
		return failResp(http.StatusOK, "listen_error", "failed to start p2p QUIC listener")
	}

	punchTimeout := m.p2pPunchTimeout
	if punchTimeout <= 0 || punchTimeout > time.Duration(p2p.MaxPunchWindowMS)*time.Millisecond {
		punchTimeout = defaultP2PPunchTimeout
	}
	attemptCtx, attemptCancel := context.WithTimeout(context.Background(), punchTimeout)

	attempt := &inFlightP2PAttempt{
		attemptID:    req.AttemptID,
		attemptIDRaw: attemptIDRaw,
		punchSecret:  punchSecret,
		deviceFP:     deviceFP,
		deviceID:     deviceID,
		targets:      targets,
		demux:        demux,
		tr:           tr,
		qListener:    qListener,
		ctx:          attemptCtx,
		cancel:       attemptCancel,
		done:         make(chan struct{}),
		createdAt:    now,
	}

	// Atomic admission & registration under authMu (prevents TOCTOU with RevokeDevice / Stop).
	m.authMu.Lock()
	nowCommit := m.now()
	if m.stopped {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "disabled", "relay manager stopped")
	}
	dev := m.isAuthorizedLocked(deviceFP)
	if dev == nil {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusForbidden, "unauthorized", "device not authorized or revoked")
	}
	if m.p2pCooldown > 0 {
		if last := m.p2pLastNegotiate[deviceFP]; !last.IsZero() && nowCommit.Sub(last) < m.p2pCooldown {
			m.authMu.Unlock()
			attempt.closeResources()
			return failResp(http.StatusTooManyRequests, "rate_limited", "negotiate cooldown active")
		}
	}
	if _, dup := m.inFlightP2P[req.AttemptID]; dup {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusBadRequest, "duplicate_attempt", "attempt_id already in flight")
	}
	if len(m.inFlightP2P) >= m.p2pMaxInFlight {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "busy", "too many concurrent p2p punch attempts")
	}
	if _, hasExisting := m.activeP2PSessions[deviceFP]; !hasExisting && len(m.activeP2PSessions) >= m.p2pMaxTotal {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "busy", "p2p session capacity reached")
	}

	attempt.deviceID = dev.DeviceID
	attempt.expectedEpoch = m.sessionEpoch
	m.inFlightP2P[req.AttemptID] = attempt
	m.p2pLastNegotiate[deviceFP] = nowCommit
	m.stopWg.Add(1)
	m.authMu.Unlock()

	go m.runP2PAttempt(attempt)

	return http.StatusOK, p2p.NegotiateResponse{
		OK:            true,
		ProtoVer:      p2p.ProtoVersion,
		AttemptID:     req.AttemptID,
		ALPN:          p2p.ALPN,
		NATType:       p2p.NATUnknown,
		SameEgress:    false,
		PunchWindowMS: int(punchTimeout.Milliseconds()),
		Candidates:    localCands,
	}
}

func (m *RelayManager) runP2PAttempt(attempt *inFlightP2PAttempt) {
	defer m.stopWg.Done()

	doneClosed := false
	finishAttempt := func() {
		if !doneClosed {
			doneClosed = true
			close(attempt.done)
		}
	}
	defer finishAttempt()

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
			KeepRespondingUntilCancel: true,
		})
		if err != nil {
			return
		}
		_, _ = ps.Run(punchCtx)
	}()

	qConn, err := attempt.qListener.Accept(attempt.ctx)

	// Stop punching immediately once Accept finishes (success, timeout, or revoke/stop).
	punchCancel()
	<-punchDone
	attempt.cancel()
	_ = attempt.qListener.Close()

	if err != nil {
		m.authMu.Lock()
		if cur := m.inFlightP2P[attempt.attemptID]; cur == attempt {
			delete(m.inFlightP2P, attempt.attemptID)
		}
		m.authMu.Unlock()
		attempt.closeResources()
		return
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	sess := &activeP2PSession{
		deviceID:  attempt.deviceID,
		deviceFP:  attempt.deviceFP,
		qConn:     qConn,
		tr:        attempt.tr,
		demux:     attempt.demux,
		cancel:    sessCancel,
		createdAt: m.now(),
	}

	// Atomically promote attempt from inFlightP2P -> activeP2PSessions under authMu.
	var replaced *activeP2PSession
	m.authMu.Lock()
	if cur := m.inFlightP2P[attempt.attemptID]; cur == attempt {
		delete(m.inFlightP2P, attempt.attemptID)
	}
	if m.stopped || attempt.aborted || m.sessionEpoch != attempt.expectedEpoch {
		m.authMu.Unlock()
		sess.closeAll("attempt aborted or manager stopped")
		return
	}
	dev := m.isAuthorizedLocked(attempt.deviceFP)
	if dev == nil {
		m.authMu.Unlock()
		sess.closeAll("device revoked")
		return
	}
	existing := m.activeP2PSessions[attempt.deviceFP]
	if existing == nil && len(m.activeP2PSessions) >= m.p2pMaxTotal {
		m.authMu.Unlock()
		sess.closeAll("p2p capacity reached")
		return
	}
	dev.LastSeen = m.now().UTC()
	sess.deviceID = dev.DeviceID
	replaced = existing
	m.activeP2PSessions[attempt.deviceFP] = sess
	m.authMu.Unlock()

	// In-flight phase is complete; release any waiter before entering long-lived AcceptStream loop.
	finishAttempt()

	if replaced != nil {
		replaced.closeAll("replaced by newer p2p session")
	}

	m.serveP2PSession(sessCtx, sess)
}

func (m *RelayManager) serveP2PSession(sessCtx context.Context, sess *activeP2PSession) {
	defer func() {
		m.authMu.Lock()
		if m.activeP2PSessions[sess.deviceFP] == sess {
			delete(m.activeP2PSessions, sess.deviceFP)
		}
		m.authMu.Unlock()
		sess.closeAll("session ended")
	}()

	for {
		stream, err := sess.qConn.AcceptStream(sessCtx)
		if err != nil {
			return
		}
		rc := &relayStreamConn{
			Conn:      p2p.NewQUICStreamConn(sess.qConn, stream),
			deviceID:  sess.deviceID,
			deviceFP:  sess.deviceFP,
			transport: RelayTransportP2P,
		}
		if !m.chanLn.Enqueue(rc) {
			return
		}
	}
}
