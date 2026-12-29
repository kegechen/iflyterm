package p2p

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type mockSTUNServer struct {
	conn   *net.UDPConn
	addr   string
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type mockSTUNConfig struct {
	mappedIP      net.IP
	mappedPort    int
	delay         time.Duration
	drop          bool
	usePlainAttr  bool
	spoofWrongTID bool
}

func startMockSTUNServer(t *testing.T, cfg mockSTUNConfig) *mockSTUNServer {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen mock stun: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &mockSTUNServer{
		conn:   pc,
		addr:   pc.LocalAddr().String(),
		cancel: cancel,
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		buf := make([]byte, 1500)
		for {
			_ = pc.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				select {
				case <-ctx.Done():
					return
				default:
				}
				continue
			}
			if n < stunHeaderLen || !IsSTUNPacket(buf[:n]) {
				continue
			}
			if cfg.drop {
				continue
			}
			var tid [12]byte
			copy(tid[:], buf[8:20])
			if cfg.delay > 0 {
				timer := time.NewTimer(cfg.delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			if cfg.spoofWrongTID {
				badTID := tid
				badTID[0] ^= 0xFF
				if spoof, err := EncodeSTUNBindingResponse(badTID, &net.UDPAddr{IP: net.IPv4(198, 51, 100, 99), Port: 9999}, true); err == nil {
					_, _ = pc.WriteToUDP(spoof, from)
				}
			}
			mappedIP := cfg.mappedIP
			if mappedIP == nil {
				mappedIP = net.IPv4(203, 0, 113, 10)
			}
			mappedPort := cfg.mappedPort
			if mappedPort == 0 {
				mappedPort = from.Port
			}
			resp, err := EncodeSTUNBindingResponse(tid, &net.UDPAddr{IP: mappedIP, Port: mappedPort}, !cfg.usePlainAttr)
			if err == nil {
				_, _ = pc.WriteToUDP(resp, from)
			}
		}
	}()
	t.Cleanup(func() {
		s.cancel()
		_ = s.conn.Close()
		s.wg.Wait()
	})
	return s
}

func TestCheckSTUNServerAndParseSTUNServers(t *testing.T) {
	valid := []string{
		"stun.chat.bilibili.com:3478",
		"stun.miwifi.com:3478",
		"stun.cloudflare.com:3478",
		"stun.l.google.com:19302",
		"203.0.113.10:3478",
		"198.51.100.20:19302",
	}
	for _, s := range valid {
		if err := CheckSTUNServer(s); err != nil {
			t.Fatalf("CheckSTUNServer(%q) unexpected error: %v", s, err)
		}
	}

	invalid := []string{
		"",
		"stun.example.com",            // missing port
		"stun.example.com:0",          // port 0
		"stun.example.com:65536",      // port > 65535
		"stun.example.com:03478",      // leading zero port
		"stun.example.com:-1",         // negative port
		"127.0.0.1:3478",              // loopback
		"0.0.0.0:3478",                // unspecified
		"0.1.2.3:3478",                // 0/8
		"10.0.0.1:3478",               // private 10/8
		"172.16.5.4:3478",             // private 172.16/12
		"192.168.1.1:3478",            // private 192.168/16
		"169.254.1.1:3478",            // link-local
		"100.64.10.1:3478",            // CGNAT
		"198.18.0.1:3478",             // Fake-IP
		"224.0.0.1:3478",              // multicast
		"240.0.0.1:3478",              // reserved
		"255.255.255.255:3478",        // broadcast
		"[::1]:3478",                  // IPv6 loopback
		"[2001:db8::1]:3478",          // IPv6 literal
		"localhost:3478",              // localhost
		"sub.localhost:3478",          // *.localhost
		"intranet-box:3478",           // single-label intranet hostname
		"intranet-box.:3478",          // single-label hostname with trailing dot
		"127.1:3478",                  // inet_aton shorthand
		"2130706433:3478",             // inet_aton decimal
		"0x7f.0.0.1:3478",             // inet_aton hex
		"0177.0.0.1:3478",             // inet_aton octal
		"bad..domain.com:3478",        // empty label
		"bad_host.example.com:3478",   // invalid char
		"stun.example.com:3478:extra", // malformed multi-colon
	}
	for _, s := range invalid {
		if err := CheckSTUNServer(s); err == nil {
			t.Fatalf("CheckSTUNServer(%q) expected error, got nil", s)
		}
	}

	parsed := ParseSTUNServers(" 203.0.113.10:3478, 127.0.0.1:3478 ; 192.168.1.1:3478 , stun.cloudflare.com:3478 , STUN.CLOUDFLARE.COM:3478 ")
	if len(parsed) != 2 || parsed[0] != "203.0.113.10:3478" || parsed[1] != "stun.cloudflare.com:3478" {
		t.Fatalf("unexpected ParseSTUNServers output: %+v", parsed)
	}
}

func TestValidateCandidatesSrflxAndDetectSameEgress(t *testing.T) {
	cands := ValidateCandidates([]Candidate{
		{Type: CandidateTypeSrflx, IP: "192.168.1.50", Port: 50000, Prio: 50}, // private disguised as srflx -> reject
		{Type: CandidateTypeSrflx, IP: "10.0.0.5", Port: 50001, Prio: 50},     // private disguised as srflx -> reject
		{Type: CandidateTypeSrflx, IP: "100.64.0.2", Port: 50002, Prio: 50},   // CGNAT -> reject
		{Type: CandidateTypeSrflx, IP: "198.18.0.2", Port: 50003, Prio: 50},   // Fake-IP -> reject
		{Type: CandidateTypeLAN, IP: "203.0.113.10", Port: 50004, Prio: 100},  // public disguised as lan -> reject
		{Type: CandidateTypeLAN, IP: "192.168.1.50", Port: 50005, Prio: 100},  // valid LAN
		{Type: CandidateTypeSrflx, IP: "203.0.113.10", Port: 61234, Prio: 50}, // valid public srflx
	}, 0)
	if len(cands) != 2 {
		t.Fatalf("expected 2 valid candidates, got %d: %+v", len(cands), cands)
	}
	if cands[0].Type != CandidateLAN || cands[1].Type != CandidateSrflx || cands[1].IP != "203.0.113.10" {
		t.Fatalf("unexpected validated candidates: %+v", cands)
	}

	local := []Candidate{
		{Type: CandidateLAN, IP: "192.168.1.10", Port: 40000},
		{Type: CandidateSrflx, IP: "203.0.113.10", Port: 51000},
	}
	peerSame := []Candidate{
		{Type: CandidateLAN, IP: "192.168.1.20", Port: 40001},
		{Type: CandidateSrflx, IP: "203.0.113.10", Port: 52000},
	}
	peerDiff := []Candidate{
		{Type: CandidateSrflx, IP: "198.51.100.20", Port: 52000},
	}
	peerPrivateSpoof := []Candidate{
		{Type: CandidateSrflx, IP: "192.168.1.10", Port: 40000},
	}
	if !DetectSameEgress(local, peerSame) {
		t.Fatal("expected DetectSameEgress=true for identical public srflx IP")
	}
	if DetectSameEgress(local, peerDiff) {
		t.Fatal("expected DetectSameEgress=false for different public srflx IPs")
	}
	if DetectSameEgress(local, peerPrivateSpoof) {
		t.Fatal("expected DetectSameEgress=false when srflx uses private IP")
	}
}

func TestRaceSTUNConeAndSymmetricAndSpoofedTID(t *testing.T) {
	// Case 1: Cone NAT (2 mock servers return identical public IP:port; server 1 also sends a forged TID first; server 2 uses plain MAPPED-ADDRESS fallback).
	s1 := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:      net.IPv4(203, 0, 113, 42),
		mappedPort:    61001,
		spoofWrongTID: true,
	})
	s2 := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:     net.IPv4(203, 0, 113, 42),
		mappedPort:   61001,
		delay:        25 * time.Millisecond,
		usePlainAttr: true,
	})

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	demux := NewDemuxPacketConn(udpConn)
	defer demux.Close()

	res, err := RaceSTUN(context.Background(), demux, []string{s1.addr, s2.addr}, STUNRaceOptions{
		Deadline:          2 * time.Second,
		Grace:             300 * time.Millisecond,
		AllowLocalForTest: true,
	})
	if err != nil {
		t.Fatalf("RaceSTUN cone: %v", err)
	}
	if res.NATType != NATCone {
		t.Fatalf("expected NATType=%q, got %q (probes=%+v)", NATCone, res.NATType, res.Probes)
	}
	if res.Mapped.IP.String() != "203.0.113.42" || res.Mapped.Port != 61001 {
		t.Fatalf("unexpected mapped addr: %v", res.Mapped)
	}
	cand, ok := res.Candidate(50)
	if !ok || cand.Type != CandidateSrflx || cand.IP != "203.0.113.42" || cand.Port != 61001 {
		t.Fatalf("unexpected Candidate(): ok=%v cand=%+v", ok, cand)
	}

	// Case 2: Symmetric NAT (2 mock servers observe same public IP with different mapped ports).
	s3 := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(203, 0, 113, 42),
		mappedPort: 62001,
	})
	s4 := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(203, 0, 113, 42),
		mappedPort: 62999,
		delay:      20 * time.Millisecond,
	})

	resSym, err := RaceSTUN(context.Background(), demux, []string{s3.addr, s4.addr}, STUNRaceOptions{
		Deadline:          2 * time.Second,
		Grace:             300 * time.Millisecond,
		AllowLocalForTest: true,
	})
	if err != nil {
		t.Fatalf("RaceSTUN symmetric: %v", err)
	}
	if resSym.NATType != NATSymmetric {
		t.Fatalf("expected NATType=%q, got %q (probes=%+v)", NATSymmetric, resSym.NATType, resSym.Probes)
	}
}

func TestRaceSTUNGraceWindowAndTimeoutCap(t *testing.T) {
	// Fast server answers immediately, slow server takes 2s -> RaceSTUN finishes right after 300ms grace window.
	fast := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(198, 51, 100, 7),
		mappedPort: 54321,
	})
	slow := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(198, 51, 100, 7),
		mappedPort: 54321,
		delay:      2 * time.Second,
	})

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	demux := NewDemuxPacketConn(udpConn)
	defer demux.Close()

	start := time.Now()
	res, err := RaceSTUN(context.Background(), demux, []string{slow.addr, fast.addr}, STUNRaceOptions{
		Deadline:          3500 * time.Millisecond,
		Grace:             300 * time.Millisecond,
		AllowLocalForTest: true,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RaceSTUN with slow peer: %v", err)
	}
	if res.NATType != NATUnknown || res.Mapped.Port != 54321 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if elapsed < 250*time.Millisecond || elapsed > 1200*time.Millisecond {
		t.Fatalf("expected RaceSTUN to finish near 300ms grace window without waiting for slow server, elapsed=%v", elapsed)
	}

	// All servers silent -> returns ErrSTUNTimeout capped at Deadline.
	silent := startMockSTUNServer(t, mockSTUNConfig{drop: true})
	startTimeout := time.Now()
	_, err = RaceSTUN(context.Background(), demux, []string{silent.addr}, STUNRaceOptions{
		Deadline:          400 * time.Millisecond,
		Grace:             100 * time.Millisecond,
		Retransmit:        []time.Duration{150 * time.Millisecond},
		AllowLocalForTest: true,
	})
	timeoutElapsed := time.Since(startTimeout)
	if !errors.Is(err, ErrSTUNTimeout) {
		t.Fatalf("expected ErrSTUNTimeout, got %v", err)
	}
	if timeoutElapsed < 350*time.Millisecond || timeoutElapsed > 1200*time.Millisecond {
		t.Fatalf("unexpected timeout duration: %v", timeoutElapsed)
	}

	// Production default (AllowLocalForTest=false) rejects loopback STUN server immediately.
	if _, err := RaceSTUN(context.Background(), demux, []string{fast.addr}, STUNRaceOptions{}); !errors.Is(err, ErrInvalidSTUNServer) {
		t.Fatalf("expected ErrInvalidSTUNServer for loopback server in default mode, got %v", err)
	}
}

func TestFilterPhysicalIPv4SnapshotsAndListenPhysicalUDP4(t *testing.T) {
	snaps := []InterfaceSnapshot{
		{
			Name:  "Loopback",
			Flags: net.FlagUp | net.FlagLoopback,
			Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
		},
		{
			Name:  "Meta", // Clash/Mihomo TUN adapter with Fake-IP
			Flags: net.FlagUp | net.FlagPointToPoint,
			Addrs: []netip.Addr{netip.MustParseAddr("198.18.0.1")},
		},
		{
			Name:  "Tailscale",
			Flags: net.FlagUp | net.FlagPointToPoint,
			Addrs: []netip.Addr{netip.MustParseAddr("100.100.1.2")},
		},
		{
			Name:  "vEthernet (WSL)",
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []netip.Addr{netip.MustParseAddr("172.26.0.1")},
		},
		{
			Name:  "Local Area Connection* 10", // Windows Mobile Hotspot
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []netip.Addr{netip.MustParseAddr("192.168.137.1")},
		},
		{
			Name:  "eth0",
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []netip.Addr{netip.MustParseAddr("10.10.1.20")},
		},
		{
			Name:  "Wi-Fi",
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []netip.Addr{netip.MustParseAddr("192.168.31.88")},
		},
	}

	// Case 1: TUN hijacked default route (defaultOutbound = 198.18.0.1) -> TUN detected, Wi-Fi prioritized over eth0 & hotspot.
	hasTUN, ips := FilterPhysicalIPv4Snapshots(snaps, netip.MustParseAddr("198.18.0.1"))
	if !hasTUN {
		t.Fatal("expected hasTUN=true when Meta/Tailscale TUN is active")
	}
	if len(ips) != 3 || ips[0] != netip.MustParseAddr("192.168.31.88") || ips[1] != netip.MustParseAddr("10.10.1.20") || ips[2] != netip.MustParseAddr("192.168.137.1") {
		t.Fatalf("unexpected physical IP order: %+v", ips)
	}

	// Case 2: No TUN, OS default route is eth0 (10.10.1.20) -> eth0 prioritized first.
	noTUNSnaps := snaps[4:]
	hasTUN2, ips2 := FilterPhysicalIPv4Snapshots(noTUNSnaps, netip.MustParseAddr("10.10.1.20"))
	if hasTUN2 {
		t.Fatal("expected hasTUN=false when only physical adapters exist")
	}
	if len(ips2) != 3 || ips2[0] != netip.MustParseAddr("10.10.1.20") {
		t.Fatalf("expected OS default outbound eth0 first, got %+v", ips2)
	}

	// ListenPhysicalUDP4 falls back safely to 0.0.0.0:0 when given an unbindable IP.
	conn, err := ListenPhysicalUDP4(netip.MustParseAddr("203.0.113.254"))
	if err != nil {
		t.Fatalf("ListenPhysicalUDP4 fallback failed: %v", err)
	}
	_ = conn.Close()

	// ListenPhysicalUDP4 binds loopback directly when valid and local.
	conn2, err := ListenPhysicalUDP4(netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatalf("ListenPhysicalUDP4 loopback failed: %v", err)
	}
	if got := conn2.LocalAddr().(*net.UDPAddr).IP.String(); got != "127.0.0.1" {
		_ = conn2.Close()
		t.Fatalf("expected bind to 127.0.0.1, got %s", got)
	}
	_ = conn2.Close()
}

func TestRaceSTUNIgnoresPoisonedNonPublicMappedIP(t *testing.T) {
	// Poisoned/hijacked servers answer immediately with private / CGNAT / Fake-IP / loopback mapped IPs.
	// Real public server answers later (350ms > 120ms grace window): if any poisoned server had
	// started graceTimer or polluted probes[0], RaceSTUN would either return a poisoned IP or exit
	// before the real public server arrives.
	poisonPrivate := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(192, 168, 1, 50),
		mappedPort: 50001,
	})
	poisonCGNAT := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(100, 64, 10, 20),
		mappedPort: 50002,
	})
	poisonFakeIP := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(198, 18, 0, 5),
		mappedPort: 50003,
	})
	realPublic := startMockSTUNServer(t, mockSTUNConfig{
		mappedIP:   net.IPv4(203, 0, 113, 88),
		mappedPort: 61234,
		delay:      250 * time.Millisecond,
	})

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	demux := NewDemuxPacketConn(udpConn)
	defer demux.Close()

	res, err := RaceSTUN(context.Background(), demux, []string{
		poisonPrivate.addr,
		poisonCGNAT.addr,
		poisonFakeIP.addr,
		realPublic.addr,
	}, STUNRaceOptions{
		Deadline:          2 * time.Second,
		Grace:             100 * time.Millisecond,
		AllowLocalForTest: true,
	})
	if err != nil {
		t.Fatalf("RaceSTUN expected real public server to win, got err=%v", err)
	}
	if res.Mapped.IP.String() != "203.0.113.88" || res.Mapped.Port != 61234 {
		t.Fatalf("expected public mapped 203.0.113.88:61234, got %v", res.Mapped)
	}
	if len(res.Probes) != 1 {
		t.Fatalf("expected poisoned probes to be excluded (len=1), got %+v", res.Probes)
	}

	// When ALL servers return non-public mapped IPs, RaceSTUN marks them dead and fails promptly (no full 2s wait).
	startAllPoison := time.Now()
	if _, err := RaceSTUN(context.Background(), demux, []string{poisonPrivate.addr, poisonCGNAT.addr}, STUNRaceOptions{
		Deadline:          2 * time.Second,
		Grace:             100 * time.Millisecond,
		AllowLocalForTest: true,
	}); !errors.Is(err, ErrSTUNTimeout) {
		t.Fatalf("expected ErrSTUNTimeout when all probes are poisoned, got %v", err)
	}
	if elapsed := time.Since(startAllPoison); elapsed > time.Second {
		t.Fatalf("expected prompt exit once all poisoned targets marked dead, elapsed=%v", elapsed)
	}
}

func TestIsCellularInterfaceNameAndLANExclusion(t *testing.T) {
	cellular := []string{
		"rmnet0", "rmnet_data0", "v4-rmnet_data1", "ccmni0", "pdp_ip0",
		"wwan0", "ril0", "seth_lte0", "clat4", " RMNET_DATA2 ",
	}
	for _, name := range cellular {
		if !IsCellularInterfaceName(name) {
			t.Fatalf("expected IsCellularInterfaceName(%q)=true", name)
		}
		if !IsVirtualOrNonLANInterfaceName(name) {
			t.Fatalf("expected IsVirtualOrNonLANInterfaceName(%q)=true", name)
		}
	}

	nonCellular := []string{"wlan0", "eth0", "en0", "Wi-Fi", "以太网", ""}
	for _, name := range nonCellular {
		if IsCellularInterfaceName(name) {
			t.Fatalf("expected IsCellularInterfaceName(%q)=false", name)
		}
	}

	// Carrier cellular interface with RFC1918 10.x.x.x must be excluded from LAN candidates.
	cands := BuildLANCandidates([]InterfaceAddr{
		{Name: "rmnet_data0", IP: "10.120.5.9"},
		{Name: "v4-rmnet_data0", IP: "10.120.5.10"},
		{Name: "ccmni0", IP: "10.88.1.2"},
		{Name: "wwan0", IP: "10.45.2.3"},
		{Name: "wlan0", IP: "192.168.1.66"},
	}, 52000, 4)
	if len(cands) != 1 || cands[0].IP != "192.168.1.66" {
		t.Fatalf("expected only wlan0 LAN candidate, got %+v", cands)
	}
}
