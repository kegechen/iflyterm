package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

type pairInfo struct {
	TailscaleInstalled bool   `json:"tailscale_installed"`
	TailscaleState     string `json:"tailscale_state"`
	TailscaleIP        string `json:"tailscale_ip"`
	MagicDNS           string `json:"magic_dns"`
	Port               int    `json:"port"`
	Scheme             string `json:"scheme"` // "http" | "https"
	TargetAddr         string `json:"target_addr"`
	DirectURL          string `json:"direct_url"`
	PairURI            string `json:"pair_uri"`
}

type lanCandidate struct {
	IP        string `json:"ip"`
	Interface string `json:"interface"`
}

type directPairInfo struct {
	Port          int            `json:"port"`
	Scheme        string         `json:"scheme"` // "http" | "https"
	SelectedIP    string         `json:"selected_ip"`
	Candidates    []lanCandidate `json:"candidates"`
	DirectURL     string         `json:"direct_url"`
	PairURI       string         `json:"pair_uri"`
	ServerRunning bool           `json:"server_running"`
	AllowLAN      bool           `json:"allow_lan"`
	NoAuth        bool           `json:"no_auth"`
}

type runningWebStatus struct {
	Running  bool
	Port     int
	Addrs    []string
	Token    string
	NoAuth   bool
	AllowLAN bool
}

func readRunningWebStatus() runningWebStatus {
	raw, err := os.ReadFile(filepath.Join(stateRootDir(), "web.json"))
	if err != nil {
		return runningWebStatus{}
	}
	var wi struct {
		PID      uint32   `json:"pid"`
		Port     int      `json:"port"`
		Addrs    []string `json:"addrs"`
		Token    string   `json:"token"`
		NoAuth   bool     `json:"no_auth"`
		AllowLAN bool     `json:"allow_lan"`
	}
	if json.Unmarshal(raw, &wi) != nil || wi.PID == 0 {
		return runningWebStatus{}
	}
	if !isProcessAlive(wi.PID) {
		return runningWebStatus{}
	}
	return runningWebStatus{
		Running:  true,
		Port:     wi.Port,
		Addrs:    wi.Addrs,
		Token:    strings.TrimSpace(wi.Token),
		NoAuth:   wi.NoAuth,
		AllowLAN: wi.AllowLAN,
	}
}

func resolveEffectivePort(port int) int {
	if port > 0 && port < 65536 {
		return port
	}
	port = 7681
	if raw, err := os.ReadFile(filepath.Join(stateRootDir(), "web.json")); err == nil {
		var wi struct {
			Port int `json:"port"`
		}
		if json.Unmarshal(raw, &wi) == nil && wi.Port > 0 && wi.Port < 65536 {
			port = wi.Port
		}
	}
	return port
}

func findTailscaleCLI() string {
	if p, err := exec.LookPath("tailscale"); err == nil && p != "" {
		return p
	}
	var fallbacks []string
	switch runtime.GOOS {
	case "darwin":
		fallbacks = []string{
			"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
			"/usr/local/bin/tailscale",
			"/opt/homebrew/bin/tailscale",
		}
	case "windows":
		for _, envKey := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
			if base := strings.TrimSpace(os.Getenv(envKey)); base != "" {
				fallbacks = append(fallbacks, filepath.Join(base, "Tailscale", "tailscale.exe"))
			}
		}
	}
	for _, cand := range fallbacks {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func isVirtualOrNonLANInterfaceName(name string) bool {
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

func isPreferredPhysicalInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	// Prefix matching for Linux systemd/classic & macOS en0..en9 (avoids false match like "xen0").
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

func lanIPPriority(ipStr, ifaceName string) int {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return 100
	}
	v4 := ip.To4()
	if v4 == nil {
		return 100
	}
	score := 50
	switch {
	case v4[0] == 192 && v4[1] == 168:
		score = 10
	case v4[0] == 10:
		score = 20
	case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
		score = 30
	}
	low := strings.ToLower(ifaceName)
	// Deprioritize Windows Mobile Hotspot / ICS virtual adapters ("本地连接* N" / "Local Area Connection* N" / 192.168.137.1)
	// so real Wi-Fi / Ethernet LAN IPs always come first, while still keeping hotspot selectable if needed.
	if (v4[0] == 192 && v4[1] == 168 && v4[2] == 137 && v4[3] == 1) ||
		strings.Contains(low, "本地连接*") || strings.Contains(low, "local area connection*") {
		score += 40
	} else if isPreferredPhysicalInterfaceName(ifaceName) {
		score -= 5
	}
	return score
}

func filterAndSortLANCandidates(raw []lanCandidate) []lanCandidate {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	seen := make(map[string]bool)
	out := []lanCandidate{}
	for _, c := range raw {
		ipStr := strings.TrimSpace(c.IP)
		if ipStr == "" {
			continue
		}
		if isVirtualOrNonLANInterfaceName(c.Interface) {
			continue
		}
		ip := net.ParseIP(ipStr)
		if ip == nil {
			continue
		}
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsMulticast() {
			continue
		}
		if cgnat.Contains(v4) || !v4.IsPrivate() {
			continue
		}
		norm := v4.String()
		if seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, lanCandidate{IP: norm, Interface: strings.TrimSpace(c.Interface)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi := lanIPPriority(out[i].IP, out[i].Interface)
		pj := lanIPPriority(out[j].IP, out[j].Interface)
		if pi != pj {
			return pi < pj
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func detectLANIPv4Candidates() []lanCandidate {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []lanCandidate{}
	}
	var raw []lanCandidate
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipNet.IP.To4(); v4 != nil {
				raw = append(raw, lanCandidate{IP: v4.String(), Interface: iface.Name})
			}
		}
	}
	return filterAndSortLANCandidates(raw)
}

// validateAndNormalizeDirectIP validates --ip for `iflyterm pair --direct`.
// For cleartext http, strictly requires RFC1918 private IPv4 (matching Android cleartext guard).
// For https, rejects loopback, unspecified, link-local, and multicast addresses.
func validateAndNormalizeDirectIP(rawIP, scheme string) (string, error) {
	s := strings.TrimSpace(rawIP)
	if s == "" {
		return "", nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return "", fmt.Errorf("--ip 不是有效的 IP 地址: %q", rawIP)
	}
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return "", fmt.Errorf("--ip 不允许使用回环/未指定/链路本地或组播地址: %q", rawIP)
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "https" {
		v4 := ip.To4()
		if v4 == nil || !v4.IsPrivate() {
			return "", fmt.Errorf("HTTP 局域网直连仅支持 RFC1918 私有 IPv4 地址（192.168.x.x / 10.x.x.x / 172.16-31.x.x），收到: %q", rawIP)
		}
		return v4.String(), nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String(), nil
	}
	return ip.String(), nil
}

func buildDirectPairInfo(selectedIP string, candidates []lanCandidate, port int, scheme string) directPairInfo {
	port = resolveEffectivePort(port)
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "https" {
		scheme = "http"
	}
	if candidates == nil {
		candidates = []lanCandidate{}
	}
	selectedIP = strings.TrimSpace(selectedIP)
	if selectedIP == "" && len(candidates) > 0 {
		selectedIP = candidates[0].IP
	}
	info := directPairInfo{
		Port:       port,
		Scheme:     scheme,
		SelectedIP: selectedIP,
		Candidates: candidates,
	}
	if selectedIP != "" {
		hostPort := net.JoinHostPort(selectedIP, strconv.Itoa(port))
		info.DirectURL = fmt.Sprintf("%s://%s", scheme, hostPort)
		// Omit addr= so Android parsePairUri selects ConnectionMode.DIRECT (LAN direct).
		q := url.Values{}
		q.Set("direct", info.DirectURL)
		info.PairURI = "iflyterm://pair?" + q.Encode()
	}
	return info
}

func detectPairInfo(port int, scheme string) pairInfo {
	port = resolveEffectivePort(port)
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "https" {
		scheme = "http"
	}
	info := pairInfo{Port: port, Scheme: scheme}
	tsExe := findTailscaleCLI()
	if tsExe == "" {
		info.TailscaleState = "not_installed"
		return info
	}
	info.TailscaleInstalled = true

	cmd := exec.Command(tsExe, "status", "--json")
	configureHiddenCmd(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		info.TailscaleState = "unreachable"
		info.TailscaleIP = detectTailscaleIPv4()
		return info
	}
	var st struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if json.Unmarshal(out, &st) == nil {
		info.TailscaleState = st.BackendState
		info.MagicDNS = strings.TrimSuffix(strings.TrimSpace(st.Self.DNSName), ".")
		for _, ip := range st.Self.TailscaleIPs {
			if strings.Contains(ip, ".") {
				info.TailscaleIP = ip
				break
			}
		}
	}
	if info.TailscaleIP == "" {
		info.TailscaleIP = detectTailscaleIPv4()
	}
	if info.TailscaleIP != "" {
		if scheme == "http" {
			info.TargetAddr = fmt.Sprintf("http://%s:%d", info.TailscaleIP, port)
			info.DirectURL = fmt.Sprintf("http://%s:%d", info.TailscaleIP, port)
		} else {
			info.TargetAddr = fmt.Sprintf("%s:%d", info.TailscaleIP, port)
			if info.MagicDNS != "" {
				info.DirectURL = fmt.Sprintf("https://%s:%d", info.MagicDNS, port)
			} else {
				info.DirectURL = fmt.Sprintf("https://%s:%d", info.TailscaleIP, port)
			}
		}
	}
	if info.TargetAddr != "" {
		q := url.Values{}
		q.Set("addr", info.TargetAddr)
		if scheme == "https" && info.MagicDNS != "" {
			q.Set("host", info.MagicDNS)
		}
		if info.DirectURL != "" {
			q.Set("direct", info.DirectURL)
		}
		info.PairURI = "iflyterm://pair?" + q.Encode()
	}
	return info
}

func isListeningLoopbackOnly(addrs []string) bool {
	if len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			host = a
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

type pairCLIOptions struct {
	Port       int
	AsJSON     bool
	DirectMode bool
	NoQR       bool
	BrowserQR  bool
	TermQR     bool
	ExplicitIP string
	Scheme     string
	ShowHelp   bool
}

func (o pairCLIOptions) qrMode() qrDisplayMode {
	switch {
	case o.NoQR:
		return qrModeNone
	case o.BrowserQR:
		return qrModeBrowser
	case o.TermQR:
		return qrModeTerm
	default:
		return qrModeAuto
	}
}

func printPairUsage(w *os.File) {
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  iflyterm pair [--port|-p 7681] [--http|--https] [--no-qr|--browser-qr|--term-qr] [--json]")
	fmt.Fprintln(w, "  iflyterm pair --direct|--lan [--ip <局域网IP>] [--port|-p 7681] [--http|--https] [--no-qr|--browser-qr|--term-qr] [--json]")
	fmt.Fprintln(w, "  iflyterm pair --relay [--invite <邀请码>|--invite-stdin] [--wait|-w] [--no-qr|--browser-qr|--term-qr] [--json]")
}

func parsePairArgs(args []string) (pairCLIOptions, error) {
	opts := pairCLIOptions{Scheme: "http"}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		val := ""
		hasEq := false
		if strings.HasPrefix(arg, "-") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				val = arg[eq+1:]
				arg = arg[:eq]
				hasEq = true
			}
		}
		switch arg {
		case "-h", "--help":
			if hasEq {
				return opts, fmt.Errorf("参数 %s 不接受赋值: %q", arg, args[i])
			}
			opts.ShowHelp = true
			return opts, nil
		case "--json":
			if hasEq {
				return opts, fmt.Errorf("参数 --json 不接受赋值: %q", args[i])
			}
			opts.AsJSON = true
		case "--direct", "--lan":
			if hasEq {
				return opts, fmt.Errorf("参数 %s 不接受赋值: %q", arg, args[i])
			}
			opts.DirectMode = true
		case "--no-qr":
			if hasEq {
				return opts, fmt.Errorf("参数 --no-qr 不接受赋值: %q", args[i])
			}
			opts.NoQR = true
		case "--browser-qr", "--web-qr":
			if hasEq {
				return opts, fmt.Errorf("参数 %s 不接受赋值: %q", arg, args[i])
			}
			opts.BrowserQR = true
		case "--term-qr":
			if hasEq {
				return opts, fmt.Errorf("参数 --term-qr 不接受赋值: %q", args[i])
			}
			opts.TermQR = true
		case "--https":
			if hasEq {
				return opts, fmt.Errorf("参数 --https 不接受赋值: %q", args[i])
			}
			opts.Scheme = "https"
		case "--http":
			if hasEq {
				return opts, fmt.Errorf("参数 --http 不接受赋值: %q", args[i])
			}
			opts.Scheme = "http"
		case "--ip":
			rawIP := val
			if !hasEq {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return opts, fmt.Errorf("--ip 缺少 IP 地址参数")
				}
				rawIP = args[i+1]
				i++
			}
			rawIP = strings.TrimSpace(rawIP)
			if rawIP == "" {
				return opts, fmt.Errorf("--ip 缺少 IP 地址参数")
			}
			opts.ExplicitIP = rawIP
			// Explicitly passing --ip implies direct LAN pairing rather than silently falling back to Tailscale.
			opts.DirectMode = true
		case "--port", "-p":
			rawPort := val
			if !hasEq {
				if i+1 >= len(args) {
					return opts, fmt.Errorf("--port 缺少端口参数")
				}
				rawPort = args[i+1]
				i++
			}
			v, err := strconv.Atoi(strings.TrimSpace(rawPort))
			if err != nil || v <= 0 || v >= 65536 {
				return opts, fmt.Errorf("--port 必须为 1..65535 之间的整数（收到: %q）", rawPort)
			}
			opts.Port = v
		default:
			return opts, fmt.Errorf("未知参数: %q（请检查拼写，或运行 iflyterm pair --help 查看可用参数）", args[i])
		}
	}
	if (opts.NoQR && (opts.BrowserQR || opts.TermQR)) || (opts.BrowserQR && opts.TermQR) {
		return opts, fmt.Errorf("--no-qr、--browser-qr 与 --term-qr 互斥，请仅指定其中一个")
	}
	return opts, nil
}

func directPairSecureStartCmd(selectedIP string, port int) string {
	bind := strings.TrimSpace(selectedIP)
	if bind == "" {
		bind = "127.0.0.1"
	}
	return fmt.Sprintf("iflyterm web-daemon start --bind %s --port %d --allow-lan", bind, port)
}

func formatDirectPairWarnings(info directPairInfo, ws runningWebStatus) []string {
	startCmd := directPairSecureStartCmd(info.SelectedIP, info.Port)
	var out []string
	if !ws.Running {
		out = append(out, fmt.Sprintf("[警告] 未检测到运行中的 iFlyTerm Web 服务，请先以默认 Token 鉴权 + 私网直连模式启动：\n  %s\n（启动后运行 iflyterm url 获取带 Token 的安全直连链接；跨网推荐使用端到端加密中转：iflyterm pair --relay --wait）", startCmd))
		return out
	}
	if !ws.AllowLAN || isListeningLoopbackOnly(ws.Addrs) {
		out = append(out, fmt.Sprintf("[警告] 当前服务未开启局域网监听或 --allow-lan（局域网设备带 Token 也会返回 403/无法连接）；请以默认 Token 鉴权模式重启：\n  iflyterm web-daemon stop && %s\n（重启后运行 iflyterm url 获取带 Token 的安全链接）", startCmd))
	}
	if ws.NoAuth {
		out = append(out, fmt.Sprintf("[安全提示] 当前服务关闭了 Token 鉴权（裸奔风险），建议切换回默认 Token 鉴权安全直连配置：\n  iflyterm web-daemon stop && %s", startCmd))
	}
	return out
}

func formatTailscalePairWarnings(port int, ws runningWebStatus) []string {
	var out []string
	if !ws.Running {
		out = append(out, fmt.Sprintf("[警告] 未检测到运行中的 iFlyTerm Web 服务，请先以默认 Token 鉴权模式启动：\n  iflyterm web-daemon start --port %d", port))
		return out
	}
	if isListeningLoopbackOnly(ws.Addrs) {
		out = append(out, fmt.Sprintf("[警告] 当前服务仅监听本机 127.0.0.1（Tailscale 无法直连），请以默认 Token 鉴权模式重启服务：\n  iflyterm web-daemon stop && iflyterm web-daemon start --port %d", port))
	}
	if ws.NoAuth {
		out = append(out, fmt.Sprintf("[安全提示] 当前服务关闭了 Token 鉴权，建议切换回默认 Token 鉴权模式：\n  iflyterm web-daemon stop && iflyterm web-daemon start --port %d", port))
	}
	return out
}
func runPairInfo(args []string) int {
	for _, a := range args {
		if a == "--relay" || strings.HasPrefix(a, "--relay=") {
			return runRelayPairCLI(args)
		}
	}
	opts, err := parsePairArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误：%v\n", err)
		printPairUsage(os.Stderr)
		return 2
	}
	if opts.ShowHelp {
		printPairUsage(os.Stdout)
		return 0
	}
	port := opts.Port
	asJSON := opts.AsJSON
	directMode := opts.DirectMode
	qrMode := opts.qrMode()
	explicitIP := opts.ExplicitIP
	scheme := opts.Scheme

	if directMode {
		normIP, err := validateAndNormalizeDirectIP(explicitIP, scheme)
		if err != nil {
			fmt.Fprintf(os.Stderr, "错误：%v\n", err)
			return 1
		}
		cands := detectLANIPv4Candidates()
		info := buildDirectPairInfo(normIP, cands, port, scheme)
		ws := readRunningWebStatus()
		info.ServerRunning = ws.Running
		info.AllowLAN = ws.AllowLAN
		info.NoAuth = ws.NoAuth

		if asJSON {
			b, _ := json.MarshalIndent(info, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		fmt.Println("==========================================")
		fmt.Println("  iFlyTerm 局域网直连配对信息")
		fmt.Println("==========================================")
		if info.SelectedIP == "" {
			fmt.Println("未自动检测到局域网私有 IPv4 地址（192.168.x.x / 10.x.x.x / 172.16-31.x.x）。")
			fmt.Println("请确认电脑已连上 Wi-Fi 或有线局域网，或手动指定：")
			fmt.Printf("  iflyterm pair --direct --ip <你的局域网IP> --port %d\n", info.Port)
			fmt.Println("==========================================")
			return 1
		}
		if normIP != "" && len(cands) > 0 {
			matched := false
			for _, c := range cands {
				if c.IP == normIP {
					matched = true
					break
				}
			}
			if !matched {
				fmt.Fprintf(os.Stderr, "[警告] 指定的 IP %s 不在本机当前活跃局域网网卡列表中，请确认手机可路由到该地址。\n", normIP)
			}
		}
		for _, warn := range formatDirectPairWarnings(info, ws) {
			fmt.Fprintln(os.Stderr, warn)
		}
		fmt.Printf("局域网 IP      : %s\n", info.SelectedIP)
		fmt.Printf("监听端口       : %d\n", info.Port)
		fmt.Printf("手机直连地址   : %s\n", info.DirectURL)
		fmt.Printf("浏览器对话地址 : %s/（同局域网电脑/平板/手机浏览器打开）\n", strings.TrimRight(info.DirectURL, "/"))
		if !ws.Running || !ws.NoAuth {
			fmt.Println("鉴权模式       : Token 鉴权（默认安全模式，运行 iflyterm url 获取带 Token 的完整链接）")
		}
		if len(info.Candidates) > 1 {
			fmt.Println("其他可选网卡 IP:")
			for _, c := range info.Candidates {
				if c.IP == info.SelectedIP {
					continue
				}
				if c.Interface != "" {
					fmt.Printf("  - %s (%s)  -> 切换命令: iflyterm pair --direct --ip %s --port %d\n", c.IP, c.Interface, c.IP, info.Port)
				} else {
					fmt.Printf("  - %s  -> 切换命令: iflyterm pair --direct --ip %s --port %d\n", c.IP, c.IP, info.Port)
				}
			}
		}
		if info.PairURI != "" {
			fmt.Println("配对链接       :", info.PairURI)
			fmt.Println("（若无法扫码，可复制上方链接在 App「主机管理与切换 → 粘贴配对链接」一键配置）")
			fmt.Println("提示：手机和电脑需连接同一 Wi-Fi / 局域网（仅建议在家庭或可信私网使用）。")
			cleanupQR := presentPairingQR(qrPresentationOptions{
				Out:         os.Stdout,
				ErrOut:      os.Stderr,
				Mode:        qrMode,
				Payload:     info.PairURI,
				Title:       "局域网直连扫码配对",
				Subtitle:    fmt.Sprintf("打开手机 iFlyTerm App → 右上角「+」→「扫码添加主机」扫描下方二维码（%s:%d）", info.SelectedIP, info.Port),
				DisplayLink: info.PairURI,
				TermIntro:   "打开手机 iFlyTerm App → 右上角「+」→「扫码添加主机」扫描下方二维码：",
				ReserveRows: 4,
			})
			defer cleanupQR()
		} else {
			fmt.Println("提示：手机和电脑需连接同一 Wi-Fi / 局域网（仅建议在家庭或可信私网使用）。")
		}
		fmt.Println("==========================================")
		return 0
	}

	info := detectPairInfo(port, scheme)
	if asJSON {
		b, _ := json.MarshalIndent(info, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Println("==========================================")
	fmt.Println("  iFlyTerm 手机端配对信息")
	fmt.Println("==========================================")
	if !info.TailscaleInstalled || info.TailscaleIP == "" {
		fmt.Println("当前未检测到活跃的 Tailscale 网络（iFlyTerm 支持多种连接方式，任选其一）：")
		fmt.Println()
		fmt.Println("  1) 官方公网端到端加密中转（推荐，跨网即用）：")
		fmt.Println("     iflyterm pair --relay --wait")
		fmt.Println("  2) 局域网直连（同 Wi-Fi，生成扫码二维码）：")
		fmt.Printf("     iflyterm pair --direct --port %d\n", info.Port)
		fmt.Println("  3) Tailscale 组网：")
		fmt.Println("     在电脑安装并登录 Tailscale (https://tailscale.com/download) 后重新运行 iflyterm pair")
		fmt.Println("==========================================")
		return 0
	}
	ws := readRunningWebStatus()
	for _, warn := range formatTailscalePairWarnings(info.Port, ws) {
		fmt.Fprintln(os.Stderr, warn)
	}
	fmt.Printf("Tailscale 状态 : %s\n", info.TailscaleState)
	fmt.Printf("Tailscale IP   : %s\n", info.TailscaleIP)
	if info.MagicDNS != "" {
		fmt.Printf("MagicDNS 域名  : %s\n", info.MagicDNS)
	}
	fmt.Printf("传输协议       : %s（外层已由 Tailscale WireGuard 端到端加密）\n", strings.ToUpper(info.Scheme))
	fmt.Printf("目标地址       : %s\n", info.TargetAddr)
	fmt.Printf("浏览器对话地址 : %s/（已连 Tailscale 的电脑/平板/手机浏览器直开即对话）\n", strings.TrimRight(info.DirectURL, "/"))
	if ws.Running && !ws.NoAuth {
		fmt.Println("                 （已启用 Token 鉴权，运行 iflyterm url 获取带 Token 的完整链接）")
	}
	if info.PairURI != "" {
		fmt.Println("配对链接       :", info.PairURI)
		fmt.Println("（若无法扫码，可复制上方链接在 App「主机管理与切换 → 粘贴配对链接」一键配置）")
		fmt.Println("提示：手机端已内置 Tailscale，扫码后按 App 提示登录同一 Tailscale 账号即可，无需手机另装 Tailscale。")
		cleanupQR := presentPairingQR(qrPresentationOptions{
			Out:         os.Stdout,
			ErrOut:      os.Stderr,
			Mode:        qrMode,
			Payload:     info.PairURI,
			Title:       "Tailscale 组网扫码配对",
			Subtitle:    fmt.Sprintf("打开手机 iFlyTerm App → 右上角「+」→「扫码添加主机」扫描下方二维码（%s）", info.TargetAddr),
			DisplayLink: info.PairURI,
			TermIntro:   "打开手机 iFlyTerm App → 右上角「+」→「扫码添加主机」扫描下方二维码：",
			ReserveRows: 4,
		})
		defer cleanupQR()
	} else {
		fmt.Println("提示：手机端已内置 Tailscale，扫码后按 App 提示登录同一 Tailscale 账号即可，无需手机另装 Tailscale。")
	}
	fmt.Println("==========================================")
	return 0
}
