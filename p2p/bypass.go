package p2p

import (
	"net"
	"net/netip"
	"sort"
	"strings"
)

// InterfaceSnapshot captures a network interface's name, flags, and assigned IPs
// for pure, testable TUN/VPN detection and physical IPv4 selection.
type InterfaceSnapshot struct {
	Name  string
	Flags net.Flags
	Addrs []netip.Addr
}

// isTUNOrVPNInterfaceName matches TUN/TAP/VPN/proxy virtual adapter names.
func isTUNOrVPNInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, pfx := range []string{
		"utun", "tun", "tap", "wintun", "wg", "tailscale",
		"clash", "mihomo", "sing-box", "singbox", "flclash",
		"v2ray", "surge", "warp", "zerotier", "wireguard", "meta",
	} {
		if strings.HasPrefix(low, pfx) || strings.Contains(low, pfx) {
			return true
		}
	}
	return false
}

// FilterPhysicalIPv4Snapshots detects whether an active TUN/VPN virtual adapter is
// present and extracts prioritized physical IPv4 bind candidates from snapshots.
// Priority order:
//  1. OS default outbound IPv4 (if it belongs to a non-virtual physical interface);
//  2. Broadcast-capable physical interfaces sorted by LANIPPriority;
//  3. Remaining non-virtual allowed IPv4 addresses.
func FilterPhysicalIPv4Snapshots(ifaces []InterfaceSnapshot, defaultOutbound netip.Addr) (hasTUN bool, physicalIPs []netip.Addr) {
	type physItem struct {
		addr         netip.Addr
		hasBroadcast bool
		score        int
	}
	var items []physItem

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		// Detect active TUN/VPN interface by name or proxy Fake-IP / CGNAT address.
		if isTUNOrVPNInterfaceName(iface.Name) {
			hasTUN = true
		}
		for _, a := range iface.Addrs {
			if !a.Is4() {
				continue
			}
			b := a.As4()
			// Proxy Fake-IP (198.18.0.0/15) or Tailscale/VPN CGNAT (100.64.0.0/10)
			if (b[0] == 198 && (b[1] == 18 || b[1] == 19)) ||
				(b[0] == 100 && b[1] >= 64 && b[1] <= 127) {
				hasTUN = true
			}
		}

		if iface.Flags&net.FlagPointToPoint != 0 || IsVirtualOrNonLANInterfaceName(iface.Name) {
			continue
		}

		hasBcast := iface.Flags&net.FlagBroadcast != 0
		for _, a := range iface.Addrs {
			if !a.Is4() {
				continue
			}
			b := a.As4()
			if !isAllowedIPv4Bytes(b) {
				continue
			}
			items = append(items, physItem{
				addr:         a,
				hasBroadcast: hasBcast,
				score:        LANIPPriority(a.String(), iface.Name),
			})
		}
	}

	if len(items) == 0 {
		return hasTUN, nil
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].hasBroadcast != items[j].hasBroadcast {
			return items[i].hasBroadcast
		}
		if items[i].score != items[j].score {
			return items[i].score < items[j].score
		}
		return items[i].addr.Less(items[j].addr)
	})

	seen := make(map[netip.Addr]struct{}, len(items))
	out := make([]netip.Addr, 0, len(items))
	add := func(a netip.Addr) {
		if _, ok := seen[a]; ok {
			return
		}
		seen[a] = struct{}{}
		out = append(out, a)
	}

	// Prefer the OS default outbound IPv4 when it maps to a genuine physical adapter
	// (if TUN hijacked the default route, defaultOutbound won't appear in items).
	if defaultOutbound.IsValid() && defaultOutbound.Is4() {
		for _, it := range items {
			if it.addr == defaultOutbound {
				add(it.addr)
				break
			}
		}
	}
	for _, it := range items {
		add(it.addr)
	}
	return hasTUN, out
}

// HasActiveTUNOrVPN reports whether the current desktop host has an active TUN/VPN
// virtual adapter that may intercept 0.0.0.0 UDP traffic. Always returns false on Android.
func HasActiveTUNOrVPN() bool {
	hasTUN, _ := detectPlatformBypass()
	return hasTUN
}

// DetectPhysicalIPv4s returns prioritized physical IPv4 bind addresses suitable for
// bypassing desktop TUN/VPN proxies. Always returns nil on Android.
func DetectPhysicalIPv4s() []netip.Addr {
	_, ips := detectPlatformBypass()
	return ips
}

// ListenPhysicalUDP4 binds a tuned udp4 socket to bindIP when valid and non-unspecified;
// if bindIP is invalid/unspecified or binding the specific IP fails, it safely falls back
// to 0.0.0.0:0.
func ListenPhysicalUDP4(bindIP netip.Addr) (*net.UDPConn, error) {
	if bindIP.IsValid() && bindIP.Is4() && !bindIP.IsUnspecified() {
		addr := &net.UDPAddr{IP: net.IP(bindIP.AsSlice()), Port: 0}
		if conn, err := net.ListenUDP("udp4", addr); err == nil {
			TuneUDPConn(conn)
			return conn, nil
		}
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	TuneUDPConn(conn)
	return conn, nil
}

// ListenBestUDP4 opens a tuned udp4 socket, automatically binding to the highest-priority
// physical IPv4 when a desktop TUN/VPN adapter is active and falling back to 0.0.0.0:0
// otherwise (and always on Android).
func ListenBestUDP4() (*net.UDPConn, netip.Addr, error) {
	hasTUN, ips := detectPlatformBypass()
	if hasTUN && len(ips) > 0 {
		for _, ip := range ips {
			if conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IP(ip.AsSlice()), Port: 0}); err == nil {
				TuneUDPConn(conn)
				return conn, ip, nil
			}
		}
	}
	conn, err := ListenPhysicalUDP4(netip.Addr{})
	return conn, netip.Addr{}, err
}

func collectSystemInterfaceSnapshots() []InterfaceSnapshot {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]InterfaceSnapshot, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		snap := InterfaceSnapshot{
			Name:  iface.Name,
			Flags: iface.Flags,
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			if parsed, ok := netip.AddrFromSlice(ip); ok {
				parsed = parsed.Unmap()
				if parsed.Is4() {
					snap.Addrs = append(snap.Addrs, parsed)
				}
			}
		}
		out = append(out, snap)
	}
	return out
}

// probeDefaultOutboundIPv4 queries the OS routing table for the default IPv4 egress
// address via a connected UDP socket (no packets are transmitted on the wire).
func probeDefaultOutboundIPv4() netip.Addr {
	conn, err := net.Dial("udp4", "8.8.8.8:53")
	if err != nil {
		return netip.Addr{}
	}
	defer conn.Close()
	u, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || u == nil {
		return netip.Addr{}
	}
	addr, ok := netip.AddrFromSlice(u.IP)
	if !ok {
		return netip.Addr{}
	}
	addr = addr.Unmap()
	if !addr.Is4() {
		return netip.Addr{}
	}
	return addr
}
