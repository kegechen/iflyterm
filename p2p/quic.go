package p2p

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	// UDPBufferSize is the target OS socket receive/send buffer size (4 MiB).
	UDPBufferSize = 4 << 20

	defaultLANPunchInterval = 50 * time.Millisecond
	defaultWANPunchInterval = 100 * time.Millisecond
	defaultAckBurstCount    = 3
	defaultAckBurstInterval = 25 * time.Millisecond
	minAckReplyInterval     = 20 * time.Millisecond
)

// TuneUDPConn enlarges UDP socket receive and send buffers on a best-effort basis.
func TuneUDPConn(pc *net.UDPConn) {
	if pc == nil {
		return
	}
	_ = pc.SetReadBuffer(UDPBufferSize)
	_ = pc.SetWriteBuffer(UDPBufferSize)
}

// NewQUICConfig returns the standardized QUIC transport configuration for iFlyTerm P2P.
// PMTUD is disabled to avoid silent blackholes when path MTU shrinks after Wi-Fi roaming,
// and receive windows are explicitly sized for high-throughput LAN transfers.
func NewQUICConfig() *quic.Config {
	return &quic.Config{
		MaxIncomingStreams:             256,
		MaxIncomingUniStreams:          -1,
		InitialStreamReceiveWindow:     2 << 20,  // 2 MiB
		MaxStreamReceiveWindow:         8 << 20,  // 8 MiB
		InitialConnectionReceiveWindow: 4 << 20,  // 4 MiB
		MaxConnectionReceiveWindow:     16 << 20, // 16 MiB
		DisablePathMTUDiscovery:        true,
		KeepAlivePeriod:                15 * time.Second,
		MaxIdleTimeout:                 45 * time.Second,
		HandshakeIdleTimeout:           10 * time.Second,
		Allow0RTT:                      false,
	}
}

// CertSPKIFP computes the lowercase 64-hex SHA-256 fingerprint of a certificate's SPKI.
func CertSPKIFP(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// VerifyPeerSPKI builds a VerifyPeerCertificate callback that pins an Ed25519 leaf
// certificate to the expected 64-character lowercase hex SHA-256 SPKI fingerprint.
func VerifyPeerSPKI(expectedFPHex string) func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if len(rawCerts) == 0 {
			return errors.New("p2p: missing peer certificate")
		}
		leaf, err := x509.ParseCertificate(rawCerts[0])
		if err != nil {
			return fmt.Errorf("p2p: parse peer certificate: %w", err)
		}
		if _, ok := leaf.PublicKey.(ed25519.PublicKey); !ok {
			return errors.New("p2p: peer certificate must use Ed25519")
		}
		if !IsLowerHex(expectedFPHex, 64) {
			return errors.New("p2p: invalid expected peer fingerprint")
		}
		gotFP := CertSPKIFP(leaf)
		gotB, _ := hex.DecodeString(gotFP)
		expB, _ := hex.DecodeString(expectedFPHex)
		if subtle.ConstantTimeCompare(gotB, expB) != 1 {
			return errors.New("p2p: peer SPKI fingerprint mismatch")
		}
		return nil
	}
}

func verifyQUICConnectionStateWithALPN(expectedALPN string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if cs.Version != tls.VersionTLS13 {
			return fmt.Errorf("p2p: unexpected TLS version 0x%x", cs.Version)
		}
		if cs.DidResume {
			return errors.New("p2p: TLS session resumption forbidden")
		}
		if expectedALPN == "" || cs.NegotiatedProtocol != expectedALPN {
			return fmt.Errorf("p2p: unexpected ALPN %q (want %q)", cs.NegotiatedProtocol, expectedALPN)
		}
		return nil
	}
}

func verifyQUICConnectionState(cs tls.ConnectionState) error {
	return verifyQUICConnectionStateWithALPN(ALPN)(cs)
}

// BuildServerTLSConfig creates a strict TLS 1.3 mTLS server config for QUIC using the default ALPN.
// verifyPeer is required so unauthenticated clients are rejected fail-closed.
func BuildServerTLSConfig(cert tls.Certificate, verifyPeer func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error) (*tls.Config, error) {
	return BuildServerTLSConfigWithALPN(cert, ALPN, verifyPeer)
}

// BuildServerTLSConfigWithALPN creates a strict TLS 1.3 mTLS server config for QUIC pinned to expectedALPN.
// verifyPeer is required so unauthenticated clients are rejected fail-closed.
func BuildServerTLSConfigWithALPN(cert tls.Certificate, expectedALPN string, verifyPeer func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error) (*tls.Config, error) {
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, errors.New("p2p: server certificate and private key are required")
	}
	expectedALPN = strings.TrimSpace(expectedALPN)
	if expectedALPN == "" {
		return nil, errors.New("p2p: server expectedALPN is required")
	}
	if verifyPeer == nil {
		return nil, errors.New("p2p: server verifyPeer callback is required")
	}
	return &tls.Config{
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{expectedALPN},
		SessionTicketsDisabled: true,
		VerifyPeerCertificate:  verifyPeer,
		VerifyConnection:       verifyQUICConnectionStateWithALPN(expectedALPN),
	}, nil
}

// BuildClientTLSConfig creates a strict TLS 1.3 mTLS client config for QUIC using the default ALPN.
// Standard CA verification is replaced by the mandatory verifyPeer SPKI pinning callback.
func BuildClientTLSConfig(cert tls.Certificate, verifyPeer func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error) (*tls.Config, error) {
	return BuildClientTLSConfigWithALPN(cert, ALPN, verifyPeer)
}

// BuildClientTLSConfigWithALPN creates a strict TLS 1.3 mTLS client config for QUIC pinned to expectedALPN.
// Standard CA verification is replaced by the mandatory verifyPeer SPKI pinning callback.
func BuildClientTLSConfigWithALPN(cert tls.Certificate, expectedALPN string, verifyPeer func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error) (*tls.Config, error) {
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, errors.New("p2p: client certificate and private key are required")
	}
	expectedALPN = strings.TrimSpace(expectedALPN)
	if expectedALPN == "" {
		return nil, errors.New("p2p: client expectedALPN is required")
	}
	if verifyPeer == nil {
		return nil, errors.New("p2p: client verifyPeer callback is required")
	}
	return &tls.Config{
		Certificates:           []tls.Certificate{cert},
		InsecureSkipVerify:     true, // Self-signed Ed25519 cert authenticated strictly by verifyPeer.
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{expectedALPN},
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
		VerifyPeerCertificate:  verifyPeer,
		VerifyConnection:       verifyQUICConnectionStateWithALPN(expectedALPN),
	}, nil
}

// QUICStreamConn adapts a *quic.Stream + *quic.Conn pair to net.Conn.
//
// Close always calls both stream.CancelRead(0) and stream.Close() so HTTP/1.1
// Keep-Alive or aborted streams never leave half-closed streams leaking MaxIncomingStreams.
type QUICStreamConn struct {
	conn      *quic.Conn
	stream    *quic.Stream
	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

var _ net.Conn = (*QUICStreamConn)(nil)

// NewQUICStreamConn wraps a QUIC bidirectional stream as a net.Conn.
func NewQUICStreamConn(conn *quic.Conn, stream *quic.Stream) *QUICStreamConn {
	return &QUICStreamConn{
		conn:   conn,
		stream: stream,
	}
}

// Stream returns the underlying *quic.Stream.
func (c *QUICStreamConn) Stream() *quic.Stream {
	return c.stream
}

// QUICConn returns the underlying *quic.Conn.
func (c *QUICStreamConn) QUICConn() *quic.Conn {
	return c.conn
}

func (c *QUICStreamConn) Read(p []byte) (int, error) {
	return c.stream.Read(p)
}

func (c *QUICStreamConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.stream.Write(p)
}

// Close aborts the receive side via CancelRead(0) and closes the send side.
func (c *QUICStreamConn) Close() error {
	c.closeOnce.Do(func() {
		c.stream.CancelRead(0)
		c.writeMu.Lock()
		c.closeErr = c.stream.Close()
		c.writeMu.Unlock()
	})
	return c.closeErr
}

func (c *QUICStreamConn) LocalAddr() net.Addr {
	return c.conn.LocalAddr()
}

func (c *QUICStreamConn) RemoteAddr() net.Addr {
	return c.conn.RemoteAddr()
}

func (c *QUICStreamConn) SetDeadline(t time.Time) error {
	return c.stream.SetDeadline(t)
}

func (c *QUICStreamConn) SetReadDeadline(t time.Time) error {
	return c.stream.SetReadDeadline(t)
}

func (c *QUICStreamConn) SetWriteDeadline(t time.Time) error {
	return c.stream.SetWriteDeadline(t)
}

// PunchTarget describes one concrete remote UDP endpoint to probe during hole punching.
type PunchTarget struct {
	Addr  *net.UDPAddr
	IsLAN bool
}

// TargetsFromCandidates converts validated Candidates into PunchTargets.
func TargetsFromCandidates(cands []Candidate) []PunchTarget {
	filtered := FilterCandidates(cands, MaxCandidates)
	out := make([]PunchTarget, 0, len(filtered))
	for _, c := range filtered {
		addr, err := c.UDPAddr()
		if err != nil {
			continue
		}
		out = append(out, PunchTarget{
			Addr:  addr,
			IsLAN: c.Type == CandidateLAN,
		})
	}
	return out
}

// PunchConfig configures a bidirectional authenticated UDP hole-punching session.
type PunchConfig struct {
	Demux            *DemuxPacketConn
	Targets          []PunchTarget
	Secret           []byte
	AttemptID        [16]byte
	IsClient         bool
	LANInterval      time.Duration
	WANInterval      time.Duration
	LANPreferWindow  time.Duration
	AckBurstCount    int
	AckBurstInterval time.Duration
	// KeepRespondingUntilCancel, when true on the server side (!IsClient), keeps the
	// punch responder running after initial bidirectional confirmation so retransmitted
	// client REQs continue receiving rate-limited ACKs until ctx is cancelled (e.g.
	// once QUIC Accept succeeds). Defaults to false.
	KeepRespondingUntilCancel bool
}

// PunchResult describes the winning bidirectionally confirmed peer UDP address.
type PunchResult struct {
	RemoteAddr *net.UDPAddr
	IsLAN      bool
	RTT        time.Duration
}

// PunchSession executes bounded-rate bidirectional authenticated UDP hole punching
// over a shared DemuxPacketConn, automatically authorizing verified peers for QUIC.
type PunchSession struct {
	cfg          PunchConfig
	sendDir      byte
	recvDir      byte
	hasLAN       bool
	lanAddrPorts map[netip.AddrPort]struct{}
}

// NewPunchSession validates cfg and constructs a PunchSession.
func NewPunchSession(cfg PunchConfig) (*PunchSession, error) {
	if cfg.Demux == nil {
		return nil, errors.New("p2p: demux connection is required")
	}
	if len(cfg.Secret) != punchSecretLen {
		return nil, ErrInvalidPunchSecret
	}
	if len(cfg.Targets) == 0 {
		return nil, errors.New("p2p: at least one punch target is required")
	}

	var validTargets []PunchTarget
	lanAddrPorts := make(map[netip.AddrPort]struct{})
	hasLAN := false
	for _, t := range cfg.Targets {
		if t.Addr == nil || t.Addr.IP == nil || t.Addr.Port <= 0 || t.Addr.Port > 65535 {
			continue
		}
		addrCopy := &net.UDPAddr{
			IP:   append(net.IP(nil), t.Addr.IP...),
			Port: t.Addr.Port,
			Zone: t.Addr.Zone,
		}
		validTargets = append(validTargets, PunchTarget{Addr: addrCopy, IsLAN: t.IsLAN})
		if t.IsLAN {
			hasLAN = true
			if ap, _, ok := udpAddrToAddrPort(addrCopy); ok {
				lanAddrPorts[ap] = struct{}{}
			}
		}
	}
	if len(validTargets) == 0 {
		return nil, errors.New("p2p: no valid punch targets")
	}

	cfg.Targets = validTargets
	cfg.Secret = append([]byte(nil), cfg.Secret...)
	if cfg.LANInterval <= 0 {
		cfg.LANInterval = defaultLANPunchInterval
	}
	if cfg.WANInterval <= 0 {
		cfg.WANInterval = defaultWANPunchInterval
	}
	if cfg.LANPreferWindow < 0 {
		cfg.LANPreferWindow = 0
	} else if cfg.LANPreferWindow == 0 && hasLAN {
		cfg.LANPreferWindow = DefaultLANPreferWindow
	}
	if cfg.AckBurstCount <= 0 {
		cfg.AckBurstCount = defaultAckBurstCount
	}
	if cfg.AckBurstInterval <= 0 {
		cfg.AckBurstInterval = defaultAckBurstInterval
	}

	sendDir := DirServerToClient
	recvDir := DirClientToServer
	if cfg.IsClient {
		sendDir = DirClientToServer
		recvDir = DirServerToClient
	}

	return &PunchSession{
		cfg:          cfg,
		sendDir:      sendDir,
		recvDir:      recvDir,
		hasLAN:       hasLAN,
		lanAddrPorts: lanAddrPorts,
	}, nil
}

func (s *PunchSession) isLANAddress(addr *net.UDPAddr) bool {
	ap, _, ok := udpAddrToAddrPort(addr)
	if !ok {
		return false
	}
	if _, exact := s.lanAddrPorts[ap]; exact {
		return true
	}
	ip := ap.Addr()
	if ip.Is4() && isPrivateIPv4Bytes(ip.As4()) {
		return true
	}
	return false
}

// Run executes bidirectional hole punching until a peer is bidirectionally confirmed
// or ctx is cancelled/timed out. When !IsClient && KeepRespondingUntilCancel is set,
// Run continues answering verified peer REQs with rate-limited ACKs until ctx is cancelled
// so a dropped server ACK cannot stall the client. All helper goroutines stop before Run returns.
func (s *PunchSession) Run(ctx context.Context) (*PunchResult, error) {
	runCtx, cancel := context.WithCancel(ctx)
	senderCtx, senderCancel := context.WithCancel(runCtx)
	var wg sync.WaitGroup
	defer func() {
		senderCancel()
		cancel()
		wg.Wait()
	}()

	startedAt := time.Now()
	keepResponding := !s.cfg.IsClient && s.cfg.KeepRespondingUntilCancel
	sendOne := func(addr *net.UDPAddr, flags byte) {
		pkt, err := EncodePunch(s.cfg.Secret, s.sendDir, s.cfg.AttemptID, flags, nil)
		if err != nil {
			return
		}
		_, _ = s.cfg.Demux.WriteTo(pkt, addr)
	}

	// Periodic REQ sender goroutines split by LAN vs WAN rate bounds.
	var lanTargets, wanTargets []*net.UDPAddr
	for _, t := range s.cfg.Targets {
		if t.IsLAN {
			lanTargets = append(lanTargets, t.Addr)
		} else {
			wanTargets = append(wanTargets, t.Addr)
		}
	}

	startSender := func(addrs []*net.UDPAddr, interval time.Duration) {
		if len(addrs) == 0 {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, a := range addrs {
				sendOne(a, FlagPunchReq)
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-senderCtx.Done():
					return
				case <-ticker.C:
					for _, a := range addrs {
						sendOne(a, FlagPunchReq)
					}
				}
			}
		}()
	}

	startSender(lanTargets, s.cfg.LANInterval)
	startSender(wanTargets, s.cfg.WANInterval)

	ackedPeers := make(map[netip.AddrPort]struct{})
	lastAckSent := make(map[netip.AddrPort]time.Time)
	sendAckBurst := func(addr *net.UDPAddr, ap netip.AddrPort) {
		now := time.Now()
		if _, already := ackedPeers[ap]; already {
			// Rate-limit repeated ACK replies to prevent amplification while answering retries.
			if prev, ok := lastAckSent[ap]; ok && now.Sub(prev) < minAckReplyInterval {
				return
			}
			lastAckSent[ap] = now
			sendOne(addr, FlagPunchAck)
			return
		}
		ackedPeers[ap] = struct{}{}
		lastAckSent[ap] = now
		sendOne(addr, FlagPunchAck)
		if s.cfg.AckBurstCount <= 1 {
			return
		}
		addrCopy := &net.UDPAddr{
			IP:   append(net.IP(nil), addr.IP...),
			Port: addr.Port,
			Zone: addr.Zone,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 1; i < s.cfg.AckBurstCount; i++ {
				timer := time.NewTimer(s.cfg.AckBurstInterval)
				select {
				case <-runCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
					sendOne(addrCopy, FlagPunchAck)
				}
			}
		}()
	}

	var (
		confirmedRes *PunchResult
		wanFallback  *PunchResult
		lanGraceC    <-chan time.Time
		lanGraceStop func()
	)
	defer func() {
		if lanGraceStop != nil {
			lanGraceStop()
		}
	}()

	punchCh := s.cfg.Demux.PunchChan()
	for {
		select {
		case <-runCtx.Done():
			if confirmedRes != nil {
				return confirmedRes, nil
			}
			if wanFallback != nil {
				return wanFallback, nil
			}
			return nil, ctx.Err()
		case <-lanGraceC:
			return wanFallback, nil
		case rawPkt := <-punchCh:
			decoded, err := DecodeAndVerifyPunch(rawPkt.Data, s.cfg.Secret, s.recvDir, s.cfg.AttemptID)
			if err != nil {
				// Invalid or reflected punch packet: silent drop, zero reply.
				continue
			}

			ap, udpAddr, ok := udpAddrToAddrPort(rawPkt.Addr)
			if !ok {
				continue
			}

			// Authorize peer immediately for QUIC on the shared socket.
			s.cfg.Demux.AllowPeer(udpAddr)

			if !decoded.IsAck() {
				sendAckBurst(udpAddr, ap)
				continue
			}

			// Received verified ACK: bidirectional connectivity is confirmed.
			isLAN := s.isLANAddress(udpAddr)
			res := &PunchResult{
				RemoteAddr: &net.UDPAddr{
					IP:   append(net.IP(nil), udpAddr.IP...),
					Port: udpAddr.Port,
					Zone: udpAddr.Zone,
				},
				IsLAN: isLAN,
				RTT:   time.Since(startedAt),
			}

			if keepResponding {
				// Server mode: send full ACK burst on first sight (rate-limited thereafter),
				// stop periodic outbound REQs, and keep answering client REQs until ctx cancels.
				sendAckBurst(udpAddr, ap)
				senderCancel()
				if confirmedRes == nil || (isLAN && !confirmedRes.IsLAN) {
					confirmedRes = res
				}
				continue
			}

			// Ensure we have also sent at least one ACK back so the peer confirms too.
			if _, already := ackedPeers[ap]; !already {
				ackedPeers[ap] = struct{}{}
				lastAckSent[ap] = time.Now()
				sendOne(udpAddr, FlagPunchAck)
			}

			if isLAN || !s.hasLAN || s.cfg.LANPreferWindow <= 0 {
				return res, nil
			}
			if wanFallback == nil {
				wanFallback = res
				t := time.NewTimer(s.cfg.LANPreferWindow)
				lanGraceC = t.C
				lanGraceStop = func() { t.Stop() }
			}
		}
	}
}
