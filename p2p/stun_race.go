package p2p

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// DefaultSTUNServers lists built-in public STUN servers ordered with fast domestic
// endpoints first and global anycast/fallback endpoints last.
var DefaultSTUNServers = []string{
	"stun.chat.bilibili.com:3478",
	"stun.miwifi.com:3478",
	"stun.cloudflare.com:3478",
	"stun.l.google.com:19302",
}

const (
	// MaxSTUNServers caps the total number of STUN servers probed per discovery attempt.
	MaxSTUNServers = 6

	// DefaultSTUNDeadline is the hard upper bound for a concurrent STUN discovery race.
	DefaultSTUNDeadline = 3500 * time.Millisecond

	// DefaultSTUNGrace is the extra collection window after the first valid STUN reply
	// to gather a second independent server reply for NAT classification.
	DefaultSTUNGrace = 300 * time.Millisecond

	// DefaultSTUNResolveTimeout caps per-host DNS resolution so poisoned domains cannot stall the race.
	DefaultSTUNResolveTimeout = 1500 * time.Millisecond

	STUNBindingRequest       uint16 = 0x0001
	STUNBindingResponse      uint16 = 0x0101
	STUNBindingError         uint16 = 0x0111
	STUNAttrMappedAddress    uint16 = 0x0001
	STUNAttrXORMappedAddress uint16 = 0x0020

	stunHeaderLen         = 20
	stunMagicCookieUint32 = 0x2112A442
)

var (
	// DefaultSTUNRetransmits defines relative retransmit offsets reusing the same TID (RFC 5389 §7.2.1).
	DefaultSTUNRetransmits = []time.Duration{
		1000 * time.Millisecond,
		2200 * time.Millisecond,
	}

	ErrInvalidSTUNServer  = errors.New("p2p: invalid or forbidden STUN server")
	ErrSTUNInvalidMessage = errors.New("p2p: invalid STUN message")
	ErrSTUNTimeout        = errors.New("p2p: STUN discovery timed out")
)

// IsPublicSTUNIPv4 reports whether ip is a routable public IPv4 address suitable for
// public STUN probing (rejects loopback, RFC1918 private, unspecified/0.0.0.0/8,
// link-local 169.254/16, CGNAT 100.64/10, Fake-IP 198.18/15, multicast, reserved, broadcast).
func IsPublicSTUNIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	b := [4]byte{v4[0], v4[1], v4[2], v4[3]}
	return isAllowedIPv4Bytes(b) && !isPrivateIPv4Bytes(b)
}

// CheckSTUNServer validates a host:port STUN server specification against SSRF and
// intranet probing:
//   - Requires explicit decimal port 1..65535 (no leading zero/sign/empty).
//   - Rejects IPv6 literals, localhost / *.localhost, C-style inet_aton numeric forms
//     (e.g. 127.1, 2130706433, 0x7f.0.0.1), and non-hostname characters.
//   - When host is an IPv4 literal, requires IsPublicSTUNIPv4 (rejects loopback,
//     RFC1918 private, link-local, CGNAT, Fake-IP, multicast, reserved, broadcast).
func CheckSTUNServer(hostPort string) error {
	s := strings.TrimSpace(hostPort)
	if s == "" || len(s) > 255 || s != hostPort {
		return fmt.Errorf("%w: %q (want host:port)", ErrInvalidSTUNServer, hostPort)
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil || host == "" || portStr == "" {
		return fmt.Errorf("%w: %q (want host:port)", ErrInvalidSTUNServer, hostPort)
	}
	if portStr[0] == '0' || strings.TrimLeft(portStr, "0123456789") != "" {
		return fmt.Errorf("%w: %q (invalid port)", ErrInvalidSTUNServer, hostPort)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%w: %q (port must be 1-65535)", ErrInvalidSTUNServer, hostPort)
	}
	if strings.Contains(host, ":") {
		return fmt.Errorf("%w: %q (IPv4/domain only)", ErrInvalidSTUNServer, hostPort)
	}

	if ip := net.ParseIP(host); ip != nil {
		addr, perr := netip.ParseAddr(host)
		if perr != nil || !addr.Is4() || !IsPublicSTUNIPv4(ip) {
			return fmt.Errorf("%w: %q (forbidden IPv4 address)", ErrInvalidSTUNServer, hostPort)
		}
		return nil
	}

	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "" || lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("%w: %q (localhost forbidden)", ErrInvalidSTUNServer, hostPort)
	}
	if strings.HasPrefix(lower, ".") || strings.Contains(lower, "..") {
		return fmt.Errorf("%w: %q (malformed domain)", ErrInvalidSTUNServer, hostPort)
	}

	labels := strings.Split(lower, ".")
	if len(labels) < 2 {
		return fmt.Errorf("%w: %q (single-label hostname forbidden)", ErrInvalidSTUNServer, hostPort)
	}
	lastLabel := labels[len(labels)-1]
	if strings.TrimLeft(lastLabel, "0123456789") == "" || isInetAtonForm(labels) {
		return fmt.Errorf("%w: %q (numeric/inet_aton host forbidden)", ErrInvalidSTUNServer, hostPort)
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("%w: %q (invalid domain label)", ErrInvalidSTUNServer, hostPort)
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("%w: %q (invalid hostname character)", ErrInvalidSTUNServer, hostPort)
			}
		}
	}
	return nil
}

// isInetAtonForm detects C-style integer IPv4 obfuscation (decimal, octal 0xxx, hex 0x..)
// that net.ParseIP rejects but OS resolvers may interpret as IPv4 addresses.
func isInetAtonForm(labels []string) bool {
	if len(labels) == 0 || len(labels) > 4 {
		return false
	}
	for _, label := range labels {
		if _, err := strconv.ParseUint(label, 0, 32); err != nil {
			return false
		}
	}
	return true
}

// ParseSTUNServers parses a comma/semicolon/whitespace-separated list of STUN servers,
// validates each via CheckSTUNServer, deduplicates, and caps at MaxSTUNServers.
func ParseSTUNServers(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
	})
	return MergeSTUNServers(fields)
}

// MergeSTUNServers merges multiple STUN server lists in priority order, filtering via
// CheckSTUNServer, deduplicating case-insensitively, and capping at MaxSTUNServers.
func MergeSTUNServers(groups ...[]string) []string {
	seen := make(map[string]struct{}, MaxSTUNServers)
	out := make([]string, 0, MaxSTUNServers)
	for _, g := range groups {
		for _, item := range g {
			s := strings.TrimSpace(item)
			if s == "" {
				continue
			}
			if err := CheckSTUNServer(s); err != nil {
				continue
			}
			key := strings.ToLower(s)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, s)
			if len(out) >= MaxSTUNServers {
				return out
			}
		}
	}
	return out
}

// EncodeSTUNBindingRequest encodes a standard 20-byte RFC 5389 Binding Request.
func EncodeSTUNBindingRequest(tid [12]byte) []byte {
	buf := make([]byte, stunHeaderLen)
	binary.BigEndian.PutUint16(buf[0:2], STUNBindingRequest)
	binary.BigEndian.PutUint16(buf[2:4], 0)
	binary.BigEndian.PutUint32(buf[4:8], stunMagicCookieUint32)
	copy(buf[8:20], tid[:])
	return buf
}

// EncodeSTUNBindingResponse encodes an RFC 5389 Binding Response with an IPv4
// XOR-MAPPED-ADDRESS (when useXOR is true) or MAPPED-ADDRESS attribute.
func EncodeSTUNBindingResponse(tid [12]byte, mapped *net.UDPAddr, useXOR bool) ([]byte, error) {
	if mapped == nil || mapped.Port <= 0 || mapped.Port > 65535 {
		return nil, ErrSTUNInvalidMessage
	}
	v4 := mapped.IP.To4()
	if v4 == nil {
		return nil, ErrSTUNInvalidMessage
	}
	buf := make([]byte, stunHeaderLen+12)
	binary.BigEndian.PutUint16(buf[0:2], STUNBindingResponse)
	binary.BigEndian.PutUint16(buf[2:4], 12)
	binary.BigEndian.PutUint32(buf[4:8], stunMagicCookieUint32)
	copy(buf[8:20], tid[:])

	attrType := STUNAttrMappedAddress
	port := uint16(mapped.Port)
	ipVal := binary.BigEndian.Uint32(v4)
	if useXOR {
		attrType = STUNAttrXORMappedAddress
		port ^= uint16(stunMagicCookieUint32 >> 16)
		ipVal ^= stunMagicCookieUint32
	}
	binary.BigEndian.PutUint16(buf[20:22], attrType)
	binary.BigEndian.PutUint16(buf[22:24], 8)
	buf[24] = 0x00
	buf[25] = 0x01 // IPv4 family
	binary.BigEndian.PutUint16(buf[26:28], port)
	binary.BigEndian.PutUint32(buf[28:32], ipVal)
	return buf, nil
}

// ParseSTUNBindingResponse validates an RFC 5389 Binding Response against expectedTID
// and extracts the IPv4 mapped address (preferring XOR-MAPPED-ADDRESS over MAPPED-ADDRESS).
func ParseSTUNBindingResponse(data []byte, expectedTID [12]byte) (*net.UDPAddr, error) {
	if len(data) < stunHeaderLen {
		return nil, ErrSTUNInvalidMessage
	}
	msgType := binary.BigEndian.Uint16(data[0:2])
	msgLen := int(binary.BigEndian.Uint16(data[2:4]))
	magic := binary.BigEndian.Uint32(data[4:8])
	if msgType != STUNBindingResponse || magic != stunMagicCookieUint32 {
		return nil, ErrSTUNInvalidMessage
	}
	if msgLen%4 != 0 || stunHeaderLen+msgLen > len(data) {
		return nil, ErrSTUNInvalidMessage
	}
	var gotTID [12]byte
	copy(gotTID[:], data[8:20])
	if gotTID != expectedTID {
		return nil, ErrSTUNInvalidMessage
	}

	var xorAddr *net.UDPAddr
	var plainAddr *net.UDPAddr
	end := stunHeaderLen + msgLen
	offset := stunHeaderLen
	for offset+4 <= end {
		attrType := binary.BigEndian.Uint16(data[offset : offset+2])
		attrLen := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		valStart := offset + 4
		valEnd := valStart + attrLen
		if valEnd > end {
			return nil, ErrSTUNInvalidMessage
		}
		if attrType == STUNAttrXORMappedAddress && attrLen >= 8 {
			if addr := parseSTUNIPv4Attr(data[valStart:valEnd], true); addr != nil {
				xorAddr = addr
			}
		} else if attrType == STUNAttrMappedAddress && attrLen >= 8 {
			if addr := parseSTUNIPv4Attr(data[valStart:valEnd], false); addr != nil {
				plainAddr = addr
			}
		}
		pad := (4 - (attrLen % 4)) % 4
		offset = valEnd + pad
	}

	if xorAddr != nil {
		return xorAddr, nil
	}
	if plainAddr != nil {
		return plainAddr, nil
	}
	return nil, ErrSTUNInvalidMessage
}

func parseSTUNIPv4Attr(val []byte, xor bool) *net.UDPAddr {
	if len(val) < 8 || val[1] != 0x01 {
		return nil
	}
	port := binary.BigEndian.Uint16(val[2:4])
	ipVal := binary.BigEndian.Uint32(val[4:8])
	if xor {
		port ^= uint16(stunMagicCookieUint32 >> 16)
		ipVal ^= stunMagicCookieUint32
	}
	if port == 0 {
		return nil
	}
	ip := make(net.IP, 4)
	binary.BigEndian.PutUint32(ip, ipVal)
	return &net.UDPAddr{IP: ip, Port: int(port)}
}

// STUNProbe records a single valid STUN server response collected on the shared socket.
type STUNProbe struct {
	Server     string        // original host:port specification
	ServerIP   string        // resolved server IPv4 string
	ServerAddr string        // resolved server ip:port
	Mapped     *net.UDPAddr  // reflexive IPv4:port observed by this server
	Elapsed    time.Duration // elapsed duration since RaceSTUN started
}

// STUNRaceOptions controls timeouts, grace window, and retransmit timing for RaceSTUN.
type STUNRaceOptions struct {
	Deadline          time.Duration
	Grace             time.Duration
	ResolveTimeout    time.Duration
	Retransmit        []time.Duration
	Resolver          *net.Resolver
	AllowLocalForTest bool // test-only: permit loopback/private STUN servers
}

// STUNRaceResult is the aggregated outcome of concurrent same-socket STUN discovery.
type STUNRaceResult struct {
	Mapped  *net.UDPAddr
	NATType string // NATCone | NATSymmetric | NATUnknown
	Server  string
	Probes  []STUNProbe
	Elapsed time.Duration
}

// Candidate converts the discovered reflexive endpoint into a validated CandidateSrflx.
func (r *STUNRaceResult) Candidate(prio int) (Candidate, bool) {
	if r == nil || r.Mapped == nil || r.Mapped.IP == nil {
		return Candidate{}, false
	}
	v4 := r.Mapped.IP.To4()
	if v4 == nil {
		return Candidate{}, false
	}
	if prio <= 0 {
		prio = 50
	}
	norm, err := ValidateCandidate(Candidate{
		Type: CandidateSrflx,
		IP:   v4.String(),
		Port: r.Mapped.Port,
		Prio: prio,
	})
	if err != nil {
		return Candidate{}, false
	}
	return norm, true
}

// ClassifyNATFromProbes determines NATType from same-socket STUN probes collected across
// independent STUN servers. If two independent servers observe the same mapped IPv4 and
// identical port -> NATCone; same mapped IPv4 and different ports -> NATSymmetric;
// otherwise NATUnknown.
func ClassifyNATFromProbes(probes []STUNProbe) string {
	if len(probes) < 2 {
		return NATUnknown
	}
	first := probes[0]
	if first.Mapped == nil || first.Mapped.IP == nil {
		return NATUnknown
	}
	firstIsLoopback := first.Mapped.IP.IsLoopback()
	if ip := net.ParseIP(first.ServerIP); ip != nil && ip.IsLoopback() {
		firstIsLoopback = true
	}
	for _, p := range probes[1:] {
		if p.Mapped == nil || p.Mapped.IP == nil {
			continue
		}
		if p.ServerIP == first.ServerIP {
			// For loopback mock tests, distinguish two local mock servers by ip:port;
			// in production public STUN servers must have distinct ServerIPs.
			if !firstIsLoopback || p.ServerAddr == first.ServerAddr {
				continue
			}
		}
		if !p.Mapped.IP.Equal(first.Mapped.IP) {
			continue
		}
		if p.Mapped.Port == first.Mapped.Port {
			return NATCone
		}
		return NATSymmetric
	}
	return NATUnknown
}

// RaceSTUN executes concurrent RFC 5389 STUN discovery over the shared DemuxPacketConn
// so the discovered reflexive IPv4:port binds to the exact same local UDP socket used for
// subsequent hole punching and QUIC.
func RaceSTUN(ctx context.Context, demux *DemuxPacketConn, servers []string, opts STUNRaceOptions) (*STUNRaceResult, error) {
	if demux == nil {
		return nil, errors.New("p2p: demux connection is required")
	}
	if opts.Deadline <= 0 {
		opts.Deadline = DefaultSTUNDeadline
	}
	if opts.Grace <= 0 {
		opts.Grace = DefaultSTUNGrace
	}
	if opts.ResolveTimeout <= 0 {
		opts.ResolveTimeout = DefaultSTUNResolveTimeout
	}
	if opts.Retransmit == nil {
		opts.Retransmit = DefaultSTUNRetransmits
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}

	rawList := servers
	if len(rawList) == 0 {
		rawList = DefaultSTUNServers
	}
	candidates := sanitizeSTUNServerList(rawList, opts.AllowLocalForTest)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: no valid STUN servers", ErrInvalidSTUNServer)
	}

	start := time.Now()
	raceCtx, cancel := context.WithTimeout(ctx, opts.Deadline)
	defer cancel()

	type resolvedItem struct {
		server string
		addr   *net.UDPAddr
	}
	resolvedCh := make(chan resolvedItem, len(candidates))
	pendingDNS := 0
	for _, s := range candidates {
		host, portStr, err := net.SplitHostPort(s)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		pendingDNS++
		go func(srv, h string, p int) {
			var addr *net.UDPAddr
			if ip := net.ParseIP(h); ip != nil {
				if v4 := ip.To4(); v4 != nil && (opts.AllowLocalForTest || IsPublicSTUNIPv4(v4)) {
					addr = &net.UDPAddr{IP: append(net.IP(nil), v4...), Port: p}
				}
			} else {
				rCtx, rCancel := context.WithTimeout(raceCtx, opts.ResolveTimeout)
				ips, rerr := resolver.LookupIPAddr(rCtx, h)
				rCancel()
				if rerr == nil {
					for _, ip := range ips {
						if v4 := ip.IP.To4(); v4 != nil && (opts.AllowLocalForTest || IsPublicSTUNIPv4(v4)) {
							addr = &net.UDPAddr{IP: append(net.IP(nil), v4...), Port: p}
							break
						}
					}
				}
			}
			resolvedCh <- resolvedItem{server: srv, addr: addr}
		}(s, host, port)
	}

	type stunTarget struct {
		server   string
		addr     *net.UDPAddr
		addrKey  string
		tid      [12]byte
		req      []byte
		sentAt   time.Time
		resends  int
		answered bool
		dead     bool
	}

	targets := make([]*stunTarget, 0, len(candidates))
	byAddr := make(map[string]*stunTarget, len(candidates))
	byTID := make(map[[12]byte]*stunTarget, len(candidates))
	var probes []STUNProbe

	var (
		graceTimer *time.Timer
		graceC     <-chan time.Time
	)
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()

	retransTicker := time.NewTicker(50 * time.Millisecond)
	defer retransTicker.Stop()

	liveCount := func() int {
		n := 0
		for _, t := range targets {
			if !t.answered && !t.dead {
				n++
			}
		}
		return n
	}

	stunCh := demux.STUNChan()
	for {
		if pendingDNS == 0 && liveCount() == 0 {
			break
		}
		if len(probes) >= 2 && ClassifyNATFromProbes(probes) != NATUnknown {
			break
		}

		select {
		case <-raceCtx.Done():
			goto done
		case <-graceC:
			goto done
		case res := <-resolvedCh:
			pendingDNS--
			if res.addr == nil {
				continue
			}
			addrKey := res.addr.String()
			if _, exists := byAddr[addrKey]; exists {
				continue
			}
			var tid [12]byte
			if _, err := rand.Read(tid[:]); err != nil {
				continue
			}
			req := EncodeSTUNBindingRequest(tid)
			t := &stunTarget{
				server:  res.server,
				addr:    res.addr,
				addrKey: addrKey,
				tid:     tid,
				req:     req,
				sentAt:  time.Now(),
			}
			byAddr[addrKey] = t
			byTID[tid] = t
			targets = append(targets, t)
			if _, err := demux.WriteTo(t.req, t.addr); err != nil {
				t.dead = true
			}
		case <-retransTicker.C:
			now := time.Now()
			for _, t := range targets {
				if t.answered || t.dead {
					continue
				}
				if t.resends < len(opts.Retransmit) && !now.Before(t.sentAt.Add(opts.Retransmit[t.resends])) {
					t.resends++
					_, _ = demux.WriteTo(t.req, t.addr)
				}
			}
		case pkt := <-stunCh:
			if len(pkt.Data) < stunHeaderLen {
				continue
			}
			var tid [12]byte
			copy(tid[:], pkt.Data[8:20])
			t, ok := byTID[tid]
			if !ok || t.answered || t.dead {
				continue
			}
			mapped, err := ParseSTUNBindingResponse(pkt.Data, t.tid)
			if err != nil {
				continue
			}
			// Reject non-public reflexive IPv4 mappings (e.g. captive portal, CGNAT,
			// local proxy or hijack returning 192.168/16, 100.64/10, 127/8, 198.18/15)
			// so they cannot poison probes[0] or prematurely trigger graceTimer.
			if !IsPublicSTUNIPv4(mapped.IP) {
				t.dead = true
				continue
			}
			t.answered = true
			probes = append(probes, STUNProbe{
				Server:     t.server,
				ServerIP:   t.addr.IP.String(),
				ServerAddr: t.addrKey,
				Mapped:     mapped,
				Elapsed:    time.Since(start),
			})
			if graceTimer == nil {
				graceTimer = time.NewTimer(opts.Grace)
				graceC = graceTimer.C
			}
		}
	}

done:
	if len(probes) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrSTUNTimeout
	}
	return &STUNRaceResult{
		Mapped:  probes[0].Mapped,
		NATType: ClassifyNATFromProbes(probes),
		Server:  probes[0].Server,
		Probes:  probes,
		Elapsed: time.Since(start),
	}, nil
}

func sanitizeSTUNServerList(raw []string, allowLocal bool) []string {
	seen := make(map[string]struct{}, MaxSTUNServers)
	out := make([]string, 0, MaxSTUNServers)
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if !allowLocal {
			if err := CheckSTUNServer(s); err != nil {
				continue
			}
		} else {
			if _, _, err := net.SplitHostPort(s); err != nil {
				continue
			}
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
		if len(out) >= MaxSTUNServers {
			break
		}
	}
	return out
}
