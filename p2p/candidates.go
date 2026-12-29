package p2p

import (
	"net"
	"net/netip"
	"sort"
	"strings"
)

// InterfaceAddr represents a single interface name and IP address snapshot,
// usable both from net.Interfaces() on desktop and ConnectivityManager cache on Android.
type InterfaceAddr struct {
	Name string
	IP   string
}

// IsCellularInterfaceName reports whether name matches common carrier cellular WWAN
// interface prefixes (whose carrier-assigned 10.x.x.x RFC1918 addresses must not be
// treated as local LAN candidates).
func IsCellularInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, pfx := range []string{
		"rmnet", "ccmni", "pdp", "wwan", "ril", "seth_lte", "clat", "v4-rmnet",
	} {
		if strings.HasPrefix(low, pfx) {
			return true
		}
	}
	return false
}

// IsVirtualOrNonLANInterfaceName filters out known VPN, TUN, cellular WWAN, container, VM, and bridge adapters.
func IsVirtualOrNonLANInterfaceName(name string) bool {
	if IsCellularInterfaceName(name) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"tailscale", "vethernet", "wsl", "docker", "podman", "br-", "veth",
		"vmware", "vmnet", "virtualbox", "vbox", "hyper-v", "virbr",
		"zerotier", "wireguard", "wg", "tun", "tap", "utun", "awdl", "llw",
		"bridge", "loopback", "bluetooth", "npcap", "clash", "mihomo", "sing-box",
		"singbox", "flclash", "v2ray", "surge", "meta", "warp", "cloudflare",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// IsPreferredPhysicalInterfaceName matches typical physical Wi-Fi / Ethernet adapter names.
func IsPreferredPhysicalInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, pfx := range []string{"enp", "eno", "ens", "wlp", "wlo", "wlan", "eth"} {
		if strings.HasPrefix(low, pfx) {
			return true
		}
	}
	if len(low) >= 3 && strings.HasPrefix(low, "en") && low[2] >= '0' && low[2] <= '9' {
		return true
	}
	for _, kw := range []string{"wi-fi", "wifi", "ethernet", "以太网"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// LANIPPriority returns a lower score for more preferred physical LAN IPv4 addresses.
func LANIPPriority(ipStr, ifaceName string) int {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil || !addr.Is4() {
		return 100
	}
	b := addr.As4()
	score := 50
	switch {
	case b[0] == 192 && b[1] == 168:
		score = 10
	case b[0] == 10:
		score = 20
	case b[0] == 172 && b[1] >= 16 && b[1] <= 31:
		score = 30
	}
	low := strings.ToLower(ifaceName)
	// Deprioritize Windows Mobile Hotspot / ICS virtual adapters while keeping them usable.
	if (b[0] == 192 && b[1] == 168 && b[2] == 137 && b[3] == 1) ||
		strings.Contains(low, "本地连接*") || strings.Contains(low, "local area connection*") {
		score += 40
	} else if IsPreferredPhysicalInterfaceName(ifaceName) {
		score -= 5
	}
	return score
}

// BuildLANCandidates extracts, filters, deduplicates, and prioritizes RFC1918 IPv4 LAN candidates
// from a list of interface addresses for the given UDP port.
func BuildLANCandidates(ifaces []InterfaceAddr, port int, maxCount int) []Candidate {
	if port <= 0 || port > 65535 || len(ifaces) == 0 {
		return nil
	}
	if maxCount <= 0 {
		maxCount = MaxCandidates
	}

	type scored struct {
		ip    string
		score int
	}
	bestByIP := make(map[string]int, len(ifaces))
	for _, ifa := range ifaces {
		if IsVirtualOrNonLANInterfaceName(ifa.Name) {
			continue
		}
		addr, err := netip.ParseAddr(strings.TrimSpace(ifa.IP))
		if err != nil || !addr.Is4() {
			continue
		}
		b := addr.As4()
		if !isAllowedIPv4Bytes(b) || !isPrivateIPv4Bytes(b) {
			continue
		}
		norm := addr.String()
		sc := LANIPPriority(norm, ifa.Name)
		if prev, ok := bestByIP[norm]; !ok || sc < prev {
			bestByIP[norm] = sc
		}
	}

	list := make([]scored, 0, len(bestByIP))
	for ip, sc := range bestByIP {
		list = append(list, scored{ip: ip, score: sc})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score < list[j].score
		}
		return list[i].ip < list[j].ip
	})
	if len(list) > maxCount {
		list = list[:maxCount]
	}

	out := make([]Candidate, 0, len(list))
	for _, item := range list {
		prio := 200 - item.score
		if prio < 1 {
			prio = 1
		}
		out = append(out, Candidate{
			Type: CandidateLAN,
			IP:   item.ip,
			Port: port,
			Prio: prio,
		})
	}
	return out
}

// CollectLocalLANCandidates enumerates up, non-loopback, non-point-to-point local interfaces
// and builds prioritized IPv4 LAN candidates for the given UDP port.
func CollectLocalLANCandidates(port int, maxCount int) []Candidate {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var raw []InterfaceAddr
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		if IsVirtualOrNonLANInterfaceName(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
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
			v4 := ip.To4()
			if v4 == nil {
				continue
			}
			raw = append(raw, InterfaceAddr{Name: iface.Name, IP: v4.String()})
		}
	}
	return BuildLANCandidates(raw, port, maxCount)
}
