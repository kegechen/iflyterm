package p2p

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"time"
)

const (
	// ProtoVersion is the current in-band P2P negotiation protocol version.
	ProtoVersion = 1

	// SignalPath is the in-band E2EE HTTP path used over Relay to exchange P2P candidates.
	SignalPath = "/_iflyterm/p2p/negotiate"

	// PingPath is the 1-RTT HTTP/1.1 probe path executed over the newly established QUIC link.
	PingPath = "/_iflyterm/p2p/ping"

	// SignalHost is the internal Host header required on all in-band P2P signaling/probe requests.
	SignalHost = "p2p-signal.tailterm.internal"

	// ALPN is the dedicated TLS 1.3 ALPN identifier for iFlyTerm P2P QUIC sessions.
	ALPN = "tailterm-p2p/1"

	// FedALPN is the physically isolated TLS 1.3 ALPN identifier for cross-host federation P2P QUIC sessions.
	FedALPN = "iflyterm-fed-p2p/1"

	// FedSignalPath is the in-band E2EE HTTP path used over Federation Relay to exchange P2P candidates.
	FedSignalPath = "/_iflyterm/fed/p2p/negotiate"

	// FedPingPath is the 1-RTT HTTP/1.1 probe path executed over the newly established Federation QUIC link.
	FedPingPath = "/_iflyterm/fed/p2p/ping"

	// FedSignalHost is the internal Host header required on all in-band Federation P2P signaling/probe requests.
	FedSignalHost = "fed-p2p-signal.iflyterm.internal"

	// MaxNegotiateBodyBytes caps the JSON signaling payload size.
	MaxNegotiateBodyBytes = 4096

	// MaxCandidates caps the number of candidates accepted in a single negotiation message.
	MaxCandidates = 8

	// DefaultPunchWindowMS is the default upper bound for UDP hole punching.
	DefaultPunchWindowMS = 5000

	// MaxPunchWindowMS is the hard upper bound for UDP hole punching.
	MaxPunchWindowMS = 5000

	// DefaultLANPreferWindow is the grace window to wait for a LAN punch win when WAN wins first.
	DefaultLANPreferWindow = 120 * time.Millisecond
)

// Mode controls whether P2P / LAN direct upgrade is attempted.
type Mode string

const (
	ModeAuto    Mode = "auto"
	ModeLANOnly Mode = "lan_only"
	ModeOff     Mode = "off"
)

// Valid reports whether m is a recognized P2P mode.
func (m Mode) Valid() bool {
	switch m {
	case ModeAuto, ModeLANOnly, ModeOff:
		return true
	default:
		return false
	}
}

// ParseMode parses a case-insensitive P2P mode string.
func ParseMode(s string) (Mode, bool) {
	m := Mode(strings.ToLower(strings.TrimSpace(s)))
	return m, m.Valid()
}

// TransportPath identifies the active data transport path.
type TransportPath string

const (
	TransportRelay  TransportPath = "relay"
	TransportLANP2P TransportPath = "lan_p2p"
	TransportWANP2P TransportPath = "wan_p2p"
)

const (
	CandidateLAN       = "lan"
	CandidateSrflx     = "srflx"
	CandidateTypeLAN   = CandidateLAN
	CandidateTypeSrflx = CandidateSrflx

	NATUnknown   = "unknown"
	NATCone      = "cone"
	NATSymmetric = "symmetric"
)

// Candidate describes a single IPv4 UDP endpoint candidate exchanged during negotiation.
type Candidate struct {
	Type string `json:"type"`
	IP   string `json:"ip"`
	Port int    `json:"port"`
	Prio int    `json:"prio,omitempty"`
}

// UDPAddr converts the candidate into a *net.UDPAddr after validation.
func (c Candidate) UDPAddr() (*net.UDPAddr, error) {
	norm, err := ValidateCandidate(c)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(norm.IP).To4()
	return &net.UDPAddr{IP: ip, Port: norm.Port}, nil
}

// NegotiateRequest is sent over the authenticated Relay tunnel from client to server.
type NegotiateRequest struct {
	ProtoVer    int         `json:"proto_ver"`
	AttemptID   string      `json:"attempt_id"`
	PunchSecret string      `json:"punch_secret"`
	ALPN        string      `json:"alpn"`
	Mode        Mode        `json:"mode,omitempty"`
	NATType     string      `json:"nat_type,omitempty"`
	Candidates  []Candidate `json:"candidates"`
}

// NegotiateResponse is returned by the server in response to NegotiateRequest.
type NegotiateResponse struct {
	OK            bool        `json:"ok"`
	ProtoVer      int         `json:"proto_ver"`
	AttemptID     string      `json:"attempt_id"`
	ALPN          string      `json:"alpn"`
	Mode          Mode        `json:"mode,omitempty"`
	NATType       string      `json:"nat_type,omitempty"`
	SameEgress    bool        `json:"same_egress,omitempty"`
	PunchWindowMS int         `json:"punch_window_ms"`
	Candidates    []Candidate `json:"candidates"`
	STUNHints     []string    `json:"stun_hints,omitempty"`
	ErrorCode     string      `json:"error_code,omitempty"`
	Message       string      `json:"message,omitempty"`
}

var (
	ErrInvalidCandidateIP   = errors.New("p2p: invalid or forbidden candidate IPv4 address")
	ErrInvalidCandidatePort = errors.New("p2p: invalid candidate port")
	ErrInvalidCandidateType = errors.New("p2p: invalid candidate type")
)

// IsAllowedCandidateIPv4 checks whether ip is a valid IPv4 address outside all
// blocked ranges: unspecified (0.0.0.0/8), loopback (127.0.0.0/8), CGNAT (100.64.0.0/10),
// link-local (169.254.0.0/16), proxy Fake-IP/benchmark (198.18.0.0/15),
// multicast (224.0.0.0/4), reserved (240.0.0.0/4), and broadcast (255.255.255.255).
func IsAllowedCandidateIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return isAllowedIPv4Bytes([4]byte{v4[0], v4[1], v4[2], v4[3]})
}

func isAllowedIPv4Bytes(b [4]byte) bool {
	// 0.0.0.0/8 (unspecified / "this network")
	if b[0] == 0 {
		return false
	}
	// 127.0.0.0/8 (loopback)
	if b[0] == 127 {
		return false
	}
	// 100.64.0.0/10 (CGNAT / Tailscale / Shared Address Space)
	if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
		return false
	}
	// 169.254.0.0/16 (link-local)
	if b[0] == 169 && b[1] == 254 {
		return false
	}
	// 198.18.0.0/15 (benchmark / TUN proxy Fake-IP)
	if b[0] == 198 && (b[1] == 18 || b[1] == 19) {
		return false
	}
	// 224.0.0.0/4 (multicast), 240.0.0.0/4 (reserved), 255.255.255.255 (broadcast)
	if b[0] >= 224 {
		return false
	}
	return true
}

func isPrivateIPv4Bytes(b [4]byte) bool {
	// 10.0.0.0/8
	if b[0] == 10 {
		return true
	}
	// 172.16.0.0/12
	if b[0] == 172 && b[1] >= 16 && b[1] <= 31 {
		return true
	}
	// 192.168.0.0/16
	if b[0] == 192 && b[1] == 168 {
		return true
	}
	return false
}

// ValidateCandidate strictly validates and normalizes an IPv4 candidate.
func ValidateCandidate(c Candidate) (Candidate, error) {
	typ := strings.ToLower(strings.TrimSpace(c.Type))
	switch typ {
	case CandidateLAN, CandidateSrflx:
	default:
		return Candidate{}, fmt.Errorf("%w: %q", ErrInvalidCandidateType, c.Type)
	}

	if c.Port <= 0 || c.Port > 65535 {
		return Candidate{}, fmt.Errorf("%w: %d", ErrInvalidCandidatePort, c.Port)
	}

	addr, err := netip.ParseAddr(strings.TrimSpace(c.IP))
	if err != nil || !addr.Is4() {
		return Candidate{}, fmt.Errorf("%w: %q", ErrInvalidCandidateIP, c.IP)
	}
	b := addr.As4()
	if !isAllowedIPv4Bytes(b) {
		return Candidate{}, fmt.Errorf("%w: %s", ErrInvalidCandidateIP, addr.String())
	}
	if typ == CandidateLAN && !isPrivateIPv4Bytes(b) {
		return Candidate{}, fmt.Errorf("%w: lan candidate must be RFC1918 private: %s", ErrInvalidCandidateIP, addr.String())
	}
	if typ == CandidateSrflx && isPrivateIPv4Bytes(b) {
		return Candidate{}, fmt.Errorf("%w: srflx candidate must be public IPv4: %s", ErrInvalidCandidateIP, addr.String())
	}

	return Candidate{
		Type: typ,
		IP:   addr.String(),
		Port: c.Port,
		Prio: c.Prio,
	}, nil
}

// ValidateCandidates validates, deduplicates, sorts, and caps candidates.
// It is an alias of FilterCandidates for callers preferring validation terminology.
func ValidateCandidates(raw []Candidate, maxCount int) []Candidate {
	return FilterCandidates(raw, maxCount)
}

// DetectSameEgress reports whether localSrflx and peerSrflx share at least one
// validated public IPv4 srflx address (indicating both peers sit behind the same NAT egress).
func DetectSameEgress(localSrflx, peerSrflx []Candidate) bool {
	if len(localSrflx) == 0 || len(peerSrflx) == 0 {
		return false
	}
	localIPs := make(map[string]struct{}, len(localSrflx))
	for _, c := range localSrflx {
		norm, err := ValidateCandidate(c)
		if err != nil || norm.Type != CandidateSrflx {
			continue
		}
		localIPs[norm.IP] = struct{}{}
	}
	if len(localIPs) == 0 {
		return false
	}
	for _, c := range peerSrflx {
		norm, err := ValidateCandidate(c)
		if err != nil || norm.Type != CandidateSrflx {
			continue
		}
		if _, ok := localIPs[norm.IP]; ok {
			return true
		}
	}
	return false
}

// FilterCandidates validates, deduplicates, sorts by descending priority (preferring LAN),
// and caps candidates to maxCount (defaults to MaxCandidates if maxCount <= 0).
func FilterCandidates(raw []Candidate, maxCount int) []Candidate {
	if maxCount <= 0 {
		maxCount = MaxCandidates
	}
	if len(raw) == 0 {
		return nil
	}

	type endpointKey struct {
		ip   string
		port int
	}
	byKey := make(map[endpointKey]Candidate, len(raw))
	for _, c := range raw {
		norm, err := ValidateCandidate(c)
		if err != nil {
			continue
		}
		k := endpointKey{ip: norm.IP, port: norm.Port}
		if prev, exists := byKey[k]; exists {
			// Prefer LAN over srflx, or higher priority on same type.
			if (norm.Type == CandidateLAN && prev.Type != CandidateLAN) ||
				(norm.Type == prev.Type && norm.Prio > prev.Prio) {
				byKey[k] = norm
			}
			continue
		}
		byKey[k] = norm
	}

	out := make([]Candidate, 0, len(byKey))
	for _, c := range byKey {
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Prio != out[j].Prio {
			return out[i].Prio > out[j].Prio
		}
		if out[i].Type != out[j].Type {
			return out[i].Type == CandidateLAN
		}
		if out[i].IP != out[j].IP {
			return out[i].IP < out[j].IP
		}
		return out[i].Port < out[j].Port
	})

	if len(out) > maxCount {
		out = out[:maxCount]
	}
	return out
}

// IsLowerHex reports whether s has exact length n and contains only [0-9a-f].
func IsLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// GenerateAttemptID returns a CSPRNG 128-bit attempt ID encoded as 32 lower-case hex characters.
func GenerateAttemptID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// GeneratePunchSecret returns a CSPRNG 256-bit punch secret encoded as 64 lower-case hex characters.
func GeneratePunchSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// DecodeAttemptID decodes a 32-character lower-case hex attempt ID into 16 raw bytes.
func DecodeAttemptID(s string) ([16]byte, error) {
	var out [16]byte
	if !IsLowerHex(s, 32) {
		return out, errors.New("p2p: attempt_id must be 32 lower-case hex chars")
	}
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 16 {
		return out, errors.New("p2p: invalid attempt_id hex")
	}
	copy(out[:], raw)
	return out, nil
}

// DecodePunchSecret decodes a 64-character lower-case hex punch secret into 32 raw bytes.
func DecodePunchSecret(s string) ([]byte, error) {
	if !IsLowerHex(s, 64) {
		return nil, errors.New("p2p: punch_secret must be 64 lower-case hex chars")
	}
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("p2p: invalid punch_secret hex")
	}
	return raw, nil
}

// ValidateNegotiateRequest validates required signaling fields on a NegotiateRequest
// using the default mobile-to-PC P2P ALPN.
func ValidateNegotiateRequest(req *NegotiateRequest) error {
	return ValidateNegotiateRequestWithALPN(req, ALPN)
}

// ValidateNegotiateRequestWithALPN validates required signaling fields on a NegotiateRequest
// against an explicit expected ALPN (e.g. ALPN or FedALPN).
func ValidateNegotiateRequestWithALPN(req *NegotiateRequest, expectedALPN string) error {
	if req == nil {
		return errors.New("p2p: nil negotiate request")
	}
	expectedALPN = strings.TrimSpace(expectedALPN)
	if expectedALPN == "" {
		return errors.New("p2p: expected alpn is required")
	}
	if req.ProtoVer != ProtoVersion {
		return fmt.Errorf("p2p: unsupported proto_ver %d", req.ProtoVer)
	}
	if !IsLowerHex(req.AttemptID, 32) {
		return errors.New("p2p: invalid attempt_id")
	}
	if !IsLowerHex(req.PunchSecret, 64) {
		return errors.New("p2p: invalid punch_secret")
	}
	if req.ALPN != expectedALPN {
		return fmt.Errorf("p2p: unsupported alpn %q", req.ALPN)
	}
	if req.Mode == "" {
		req.Mode = ModeAuto
	}
	if !req.Mode.Valid() || req.Mode == ModeOff {
		return fmt.Errorf("p2p: invalid mode %q", req.Mode)
	}
	return nil
}
