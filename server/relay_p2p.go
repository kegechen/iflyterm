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
	"net/netip"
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
	boundPhysicalLANPrio     = 250
	defaultServerSrflxPrio   = 50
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
	probing       bool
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

// P2PStats returns the current count of active P2P QUIC sessions and in-flight punch/probe attempts.
func (m *RelayManager) P2PStats() (active int, inFlight int) {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return len(m.activeP2PSessions), len(m.inFlightP2P)
}

// P2PProbingCount returns the current number of negotiate requests actively probing (pre-punch/STUN).
func (m *RelayManager) P2PProbingCount() int {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	n := 0
	for _, att := range m.inFlightP2P {
		if att.probing {
			n++
		}
	}
	return n
}

func configuredP2PModeFromEnv() p2p.Mode {
	if env := strings.TrimSpace(os.Getenv("IFLYTERM_P2P_MODE")); env != "" {
		if mode, ok := p2p.ParseMode(env); ok {
			return mode
		}
	}
	return p2p.ModeAuto
}

func (m *RelayManager) effectiveP2PMode() p2p.Mode {
	m.authMu.Lock()
	ov := m.p2pModeOverride
	m.authMu.Unlock()
	if ov.Valid() {
		return ov
	}
	return configuredP2PModeFromEnv()
}

func resolveAttemptP2PMode(serverMode, clientMode p2p.Mode) p2p.Mode {
	if serverMode == p2p.ModeOff {
		return p2p.ModeOff
	}
	if serverMode == p2p.ModeLANOnly || clientMode == p2p.ModeLANOnly {
		return p2p.ModeLANOnly
	}
	return p2p.ModeAuto
}

func (m *RelayManager) effectiveSTUNServers() []string {
	if len(m.p2pSTUNServersOverride) > 0 {
		return append([]string(nil), m.p2pSTUNServersOverride...)
	}
	if env := strings.TrimSpace(os.Getenv("IFLYTERM_STUN_SERVERS")); env != "" {
		if parsed := p2p.ParseSTUNServers(env); len(parsed) > 0 {
			return parsed
		}
	}
	return append([]string(nil), p2p.DefaultSTUNServers...)
}

func (m *RelayManager) effectiveSTUNRaceOptions() p2p.STUNRaceOptions {
	if m.p2pSTUNOpts != nil {
		opts := *m.p2pSTUNOpts
		if opts.Deadline <= 0 || opts.Deadline > p2p.DefaultSTUNDeadline {
			opts.Deadline = p2p.DefaultSTUNDeadline
		}
		return opts
	}
	return p2p.STUNRaceOptions{
		Deadline:       p2p.DefaultSTUNDeadline,
		Grace:          p2p.DefaultSTUNGrace,
		ResolveTimeout: p2p.DefaultSTUNResolveTimeout,
	}
}

func (m *RelayManager) listenP2PUDP4() (*net.UDPConn, netip.Addr, error) {
	if m.p2pListenUDPFn != nil {
		return m.p2pListenUDPFn()
	}
	if m.p2pBindIP != "" {
		ip := net.ParseIP(m.p2pBindIP)
		if ip != nil {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: 0})
			if err != nil {
				return nil, netip.Addr{}, err
			}
			p2p.TuneUDPConn(conn)
			if parsed, ok := netip.AddrFromSlice(ip.To4()); ok && !parsed.IsUnspecified() && !parsed.IsLoopback() {
				return conn, parsed, nil
			}
			return conn, netip.Addr{}, nil
		}
	}
	return p2p.ListenBestUDP4()
}

func (m *RelayManager) collectLocalP2PCandidates(localPort int, boundIP netip.Addr) []p2p.Candidate {
	if m.p2pLocalCandsFn != nil {
		base := m.p2pLocalCandsFn(localPort)
		if boundIP.IsValid() && boundIP.Is4() {
			bc := p2p.Candidate{
				Type: p2p.CandidateLAN,
				IP:   boundIP.String(),
				Port: localPort,
				Prio: boundPhysicalLANPrio,
			}
			if norm, err := p2p.ValidateCandidate(bc); err == nil {
				merged := make([]p2p.Candidate, 0, len(base)+1)
				merged = append(merged, norm)
				for _, c := range base {
					if c.IP == norm.IP && c.Port == norm.Port {
						continue
					}
					merged = append(merged, c)
				}
				return merged
			}
		}
		return base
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
			merged := make([]p2p.Candidate, 0, len(raw)+1)
			merged = append(merged, norm)
			merged = append(merged, raw...)
			return p2p.FilterCandidates(merged, defaultP2PLANCandLimit)
		}
	}
	return raw
}

func (m *RelayManager) filterClientP2PTargets(cands []p2p.Candidate, mode p2p.Mode) (targets []p2p.PunchTarget, peerSrflx []p2p.Candidate, hasPeerLAN bool) {
	if m.p2pFilterTgtFn != nil {
		filtered := cands
		if mode == p2p.ModeLANOnly {
			var lanOnly []p2p.Candidate
			for _, c := range cands {
				if strings.EqualFold(strings.TrimSpace(c.Type), p2p.CandidateLAN) {
					lanOnly = append(lanOnly, c)
				}
			}
			filtered = lanOnly
		}
		targets = m.p2pFilterTgtFn(filtered)
		for _, t := range targets {
			if t.IsLAN {
				hasPeerLAN = true
			}
		}
		if mode == p2p.ModeAuto {
			for _, c := range p2p.ValidateCandidates(cands, p2p.MaxCandidates) {
				if c.Type == p2p.CandidateSrflx {
					peerSrflx = append(peerSrflx, c)
				}
			}
		}
		return targets, peerSrflx, hasPeerLAN
	}

	validated := p2p.ValidateCandidates(cands, p2p.MaxCandidates)
	var allowed []p2p.Candidate
	for _, c := range validated {
		if mode == p2p.ModeLANOnly && c.Type != p2p.CandidateLAN {
			continue
		}
		allowed = append(allowed, c)
		if c.Type == p2p.CandidateLAN {
			hasPeerLAN = true
		} else if c.Type == p2p.CandidateSrflx {
			peerSrflx = append(peerSrflx, c)
		}
	}
	return p2p.TargetsFromCandidates(allowed), peerSrflx, hasPeerLAN
}

// wrapRelayInternalHandler wraps relayHTTP.Handler (and NEVER the shared local/Tailscale/LAN srv)
// so /_iflyterm/* internal signaling endpoints are physically unreachable on non-relay listeners,
// and enforces Fail-Closed 403 defense-in-depth for temporary RelayTransportWeb sessions on
// all high-risk routes (§4.4) before dispatching to the business mux.
func wrapRelayInternalHandler(relayMgr *RelayManager, next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Defense-in-depth: block temporary public Web gateway sessions on ALL §4.4 high-risk
		// routes (including /_iflyterm/*) with Fail-Closed 403 before entering mux or handlers.
		if ra, ok := RelayAuthFromContext(r.Context()); ok && ra.IsWebGateway() {
			if isWebGatewayBlockedPCRoute(r) {
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Forbidden: route not permitted for web gateway session", http.StatusForbidden)
				return
			}
		}

		rawPath := ""
		if r.URL != nil {
			rawPath = r.URL.Path
		}
		lowerRaw := strings.ToLower(rawPath)
		cleaned := strings.ToLower(path.Clean("/" + rawPath))
		inNamespace := rawPath == p2p.SignalPath ||
			rawPath == p2p.PingPath ||
			lowerRaw == "/_iflyterm" ||
			strings.HasPrefix(lowerRaw, p2pSignalNamespacePrefix) ||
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
		case webSessionPathGrant:
			handleRelayWebSessionGrant(relayMgr, w, r)
		case webSessionPathList:
			handleRelayWebSessionList(relayMgr, w, r)
		case webSessionPathRevoke:
			handleRelayWebSessionRevoke(relayMgr, w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func validateMobileInternalRequest(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) (RelayAuthContext, bool) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")

	if relayMgr == nil {
		http.Error(w, "Forbidden: relay manager unavailable", http.StatusForbidden)
		return RelayAuthContext{}, false
	}
	auth, ok := RelayAuthFromContext(r.Context())
	if !ok || !auth.IsMobileMTLS() || !relayMgr.IsDeviceAuthorized(auth.MobileDeviceFP) {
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
	auth, ok := validateMobileInternalRequest(relayMgr, w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != RelayTransportMobileP2P {
		http.Error(w, "Forbidden: ping requires p2p transport", http.StatusForbidden)
		return
	}
	writeP2PJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"transport": "p2p",
	})
}

func handleRelayP2PNegotiate(relayMgr *RelayManager, w http.ResponseWriter, r *http.Request) {
	auth, ok := validateMobileInternalRequest(relayMgr, w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if auth.Transport != RelayTransportMobileRelay {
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
			Mode:      p2p.ModeOff,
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

	status, resp := relayMgr.handleP2PNegotiate(r.Context(), auth.MobileDeviceFP, auth.MobileDeviceID, &req)
	writeP2PJSON(w, status, resp)
}

func (m *RelayManager) handleP2PNegotiate(reqCtx context.Context, deviceFP, deviceID string, req *p2p.NegotiateRequest) (int, p2p.NegotiateResponse) {
	serverMode := m.effectiveP2PMode()
	effectiveMode := resolveAttemptP2PMode(serverMode, req.Mode)

	failResp := func(status int, code, msg string) (int, p2p.NegotiateResponse) {
		return status, p2p.NegotiateResponse{
			OK:        false,
			ProtoVer:  p2p.ProtoVersion,
			AttemptID: req.AttemptID,
			ALPN:      p2p.ALPN,
			Mode:      effectiveMode,
			ErrorCode: code,
			Message:   msg,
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

	targets, peerSrflx, hasPeerLAN := m.filterClientP2PTargets(req.Candidates, effectiveMode)
	if len(targets) == 0 {
		if effectiveMode == p2p.ModeLANOnly {
			return failResp(http.StatusOK, "no_candidates", "no valid LAN IPv4 candidates from client")
		}
		return failResp(http.StatusOK, "no_candidates", "no valid IPv4 candidates from client")
	}

	if m.id == nil {
		return failResp(http.StatusInternalServerError, "tls_error", "pc identity unavailable")
	}

	// Atomically pre-check and reserve an in-flight probing slot under authMu BEFORE allocating
	// any OS UDP socket or starting RaceSTUN (prevents concurrent STUN/socket amplification and
	// cooldown bypass during slow STUN probes).
	now := m.now()
	probeBaseCtx := reqCtx
	if probeBaseCtx == nil {
		probeBaseCtx = context.Background()
	}
	probeCtx, probeCancel := context.WithCancel(probeBaseCtx)

	m.authMu.Lock()
	if m.stopped {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "disabled", "relay manager stopped")
	}
	dev := m.isAuthorizedLocked(deviceFP)
	if dev == nil {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusForbidden, "unauthorized", "device not authorized or revoked")
	}
	if m.p2pCooldown > 0 {
		if last := m.p2pLastNegotiate[deviceFP]; !last.IsZero() && now.Sub(last) < m.p2pCooldown {
			m.authMu.Unlock()
			probeCancel()
			return failResp(http.StatusTooManyRequests, "rate_limited", "negotiate cooldown active")
		}
	}
	if _, dup := m.inFlightP2P[req.AttemptID]; dup {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusBadRequest, "duplicate_attempt", "attempt_id already in flight")
	}
	for _, att := range m.inFlightP2P {
		if att.probing && att.deviceFP == deviceFP {
			m.authMu.Unlock()
			probeCancel()
			return failResp(http.StatusOK, "busy", "device already has a p2p probe in progress")
		}
	}
	if len(m.inFlightP2P) >= m.p2pMaxInFlight {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "busy", "too many concurrent p2p punch attempts")
	}
	if _, hasExisting := m.activeP2PSessions[deviceFP]; !hasExisting && len(m.activeP2PSessions) >= m.p2pMaxTotal {
		m.authMu.Unlock()
		probeCancel()
		return failResp(http.StatusOK, "busy", "p2p session capacity reached")
	}

	probeAttempt := &inFlightP2PAttempt{
		attemptID:     req.AttemptID,
		deviceFP:      deviceFP,
		deviceID:      dev.DeviceID,
		expectedEpoch: m.sessionEpoch,
		ctx:           probeCtx,
		cancel:        probeCancel,
		done:          make(chan struct{}),
		probing:       true,
		createdAt:     now,
	}
	m.inFlightP2P[req.AttemptID] = probeAttempt
	m.p2pLastNegotiate[deviceFP] = now
	m.authMu.Unlock()

	ownsProbeSlot := true
	defer func() {
		if ownsProbeSlot {
			m.authMu.Lock()
			if cur := m.inFlightP2P[req.AttemptID]; cur == probeAttempt {
				delete(m.inFlightP2P, req.AttemptID)
			}
			m.authMu.Unlock()
			probeCancel()
			close(probeAttempt.done)
		}
	}()

	udpConn, boundIP, err := m.listenP2PUDP4()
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
	localLANCands := m.collectLocalP2PCandidates(localPort, boundIP)
	hasLocalLAN := len(localLANCands) > 0

	ownsUDP = false
	demux := p2p.NewDemuxPacketConn(udpConn)
	ownsDemux := true
	defer func() {
		if ownsDemux {
			_ = demux.Close()
		}
	}()

	// In auto mode, perform same-socket concurrent STUN discovery over demux.
	// In lan_only mode, zero STUN packets are emitted.
	// If STUN times out or fails (e.g. corporate intranet blocking UDP 3478), fail open to LAN candidates.
	localNATType := p2p.NATUnknown
	var localSrflx []p2p.Candidate
	if effectiveMode == p2p.ModeAuto {
		stunServers := m.effectiveSTUNServers()
		stunOpts := m.effectiveSTUNRaceOptions()
		stunCtx, stunCancel := context.WithTimeout(probeCtx, stunOpts.Deadline)
		stunRes, stunErr := p2p.RaceSTUN(stunCtx, demux, stunServers, stunOpts)
		stunCancel()
		if stunErr == nil && stunRes != nil {
			if stunRes.NATType != "" {
				localNATType = stunRes.NATType
			}
			stunSrv := strings.TrimSpace(stunRes.Server)
			if stunRes.NATType != "" || stunSrv != "" {
				m.authMu.Lock()
				if stunRes.NATType != "" {
					m.p2pLastNATType = stunRes.NATType
				}
				if stunSrv != "" {
					m.p2pLastSTUNServer = stunSrv
				}
				m.authMu.Unlock()
			}
			if srflxCand, ok := stunRes.Candidate(defaultServerSrflxPrio); ok {
				localSrflx = append(localSrflx, srflxCand)
			}
		}
	}

	localCands := make([]p2p.Candidate, 0, len(localLANCands)+len(localSrflx))
	localCands = append(localCands, localLANCands...)
	localCands = append(localCands, localSrflx...)
	if m.p2pLocalCandsFn == nil {
		localCands = p2p.FilterCandidates(localCands, p2p.MaxCandidates)
	}
	if len(localCands) == 0 {
		return failResp(http.StatusOK, "no_candidates", "no usable local IPv4 candidates on server")
	}

	sameEgress := p2p.DetectSameEgress(localSrflx, peerSrflx)

	// Fast-fail symmetric-vs-symmetric WAN attempts when no common LAN path exists
	// to avoid wasting the 5s hole-punching window and UDP socket slot.
	peerNAT := strings.ToLower(strings.TrimSpace(req.NATType))
	hasUsableLAN := hasPeerLAN && hasLocalLAN
	if !sameEgress && localNATType == p2p.NATSymmetric && peerNAT == p2p.NATSymmetric && !hasUsableLAN {
		return http.StatusOK, p2p.NegotiateResponse{
			OK:         false,
			ProtoVer:   p2p.ProtoVersion,
			AttemptID:  req.AttemptID,
			ALPN:       p2p.ALPN,
			Mode:       effectiveMode,
			NATType:    localNATType,
			SameEgress: false,
			ErrorCode:  "symmetric_nat",
			Message:    "both peers behind symmetric NAT without usable LAN path",
		}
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

	tr := &quic.Transport{Conn: demux}
	qListener, err := tr.Listen(tlsCfg, p2p.NewQUICConfig())
	if err != nil {
		_ = tr.Close()
		return failResp(http.StatusOK, "listen_error", "failed to start p2p QUIC listener")
	}
	ownsDemux = false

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

	// Atomically transfer ownership from probeAttempt -> active punching attempt under authMu
	// (prevents TOCTOU with RevokeDevice / Stop without dropping the reserved slot).
	m.authMu.Lock()
	if m.stopped || probeAttempt.aborted || m.sessionEpoch != probeAttempt.expectedEpoch {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "disabled", "relay manager stopped")
	}
	dev = m.isAuthorizedLocked(deviceFP)
	if dev == nil {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusForbidden, "unauthorized", "device not authorized or revoked")
	}
	if m.inFlightP2P[req.AttemptID] != probeAttempt {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "busy", "p2p probe reservation lost")
	}
	if _, hasExisting := m.activeP2PSessions[deviceFP]; !hasExisting && len(m.activeP2PSessions) >= m.p2pMaxTotal {
		m.authMu.Unlock()
		attempt.closeResources()
		return failResp(http.StatusOK, "busy", "p2p session capacity reached")
	}

	attempt.deviceID = dev.DeviceID
	attempt.expectedEpoch = probeAttempt.expectedEpoch
	m.inFlightP2P[req.AttemptID] = attempt
	m.stopWg.Add(1)
	ownsProbeSlot = false
	m.authMu.Unlock()

	probeCancel()
	close(probeAttempt.done)

	go m.runP2PAttempt(attempt)

	return http.StatusOK, p2p.NegotiateResponse{
		OK:            true,
		ProtoVer:      p2p.ProtoVersion,
		AttemptID:     req.AttemptID,
		ALPN:          p2p.ALPN,
		Mode:          effectiveMode,
		NATType:       localNATType,
		SameEgress:    sameEgress,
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
			LANPreferWindow:           p2p.DefaultLANPreferWindow,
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
			Conn:           p2p.NewQUICStreamConn(sess.qConn, stream),
			transport:      RelayTransportMobileP2P,
			mobileDeviceID: sess.deviceID,
			mobileDeviceFP: sess.deviceFP,
		}
		if !m.chanLn.Enqueue(rc) {
			return
		}
	}
}
