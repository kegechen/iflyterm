package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type webAccessURL struct {
	Scope     string `json:"scope"` // "local" | "tailscale" | "lan" | "custom"
	Label     string `json:"label"`
	URL       string `json:"url"`
	Reachable bool   `json:"reachable"`
	Note      string `json:"note,omitempty"`
}

type runningWebInfo struct {
	PID      uint32   `json:"pid"`
	Port     int      `json:"port"`
	Addrs    []string `json:"addrs"`
	Token    string   `json:"token"`
	NoAuth   bool     `json:"no_auth"`
	AllowLAN bool     `json:"allow_lan"`
	Version  string   `json:"version"`
}

type webURLBuildOpts struct {
	Addrs        []string
	Port         int
	Token        string
	NoAuth       bool
	AllowLAN     bool
	TerminalMode bool
	PID          uint32
	NoToken      bool
}

type webURLPrintOpts struct {
	TerminalMode  bool
	NoAuth        bool
	RedactedToken bool
	ShowTermHint  bool
}

// validateExternalWebURL strictly validates a browser URL before handing it to OS launchers.
func validateExternalWebURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("empty url")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '\\' {
			return fmt.Errorf("url contains unsafe character")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported url scheme: %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("url must not contain userinfo")
	}
	if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("url missing host")
	}
	return nil
}

// appendUITicketToURL appends a single-use ui_ticket query parameter to a valid HTTP(S) URL.
func appendUITicketToURL(rawURL, ticket string) string {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" || strings.TrimSpace(rawURL) == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set("ui_ticket", ticket)
	u.RawQuery = q.Encode()
	return u.String()
}

func isValidBootstrapUITicket(ticket string) bool {
	if len(ticket) < 16 || len(ticket) > 256 {
		return false
	}
	for _, r := range ticket {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// requestLocalUITicketBootstrap silently requests a single-use browser ui_ticket from the local
// web daemon's POST /api/fed/ui-session/bootstrap endpoint using admin.json's X-IFlyTerm-Admin-Token.
// On any error (missing admin.json, mismatched PID, daemon unreachable, non-200), returns "" so
// `iflyterm url` cleanly falls back to the base URL without blocking the user.
func requestLocalUITicketBootstrap(stateDir string, webPort int, daemonPID uint32, client *http.Client) string {
	if webPort <= 0 || webPort > 65535 {
		return ""
	}
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		dir = stateRootDir()
	}
	raw, err := os.ReadFile(filepath.Join(dir, "admin.json"))
	if err != nil {
		return ""
	}
	var adm adminInfoFile
	if json.Unmarshal(raw, &adm) != nil {
		return ""
	}
	admToken := strings.TrimSpace(adm.Token)
	if len(admToken) < 16 {
		return ""
	}
	if daemonPID > 0 && adm.PID > 0 && adm.PID != daemonPID {
		return ""
	}
	hc := client
	if hc == nil {
		var closeHC func()
		hc, closeHC = doctorLocalHTTPClient(1200 * time.Millisecond)
		defer closeHC()
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/fed/ui-session/bootstrap", webPort)
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-IFlyTerm-Admin-Token", admToken)
	resp, err := hc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var doc struct {
		OK       bool   `json:"ok"`
		UITicket string `json:"ui_ticket"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024)).Decode(&doc); err != nil || !doc.OK {
		return ""
	}
	ticket := strings.TrimSpace(doc.UITicket)
	if !isValidBootstrapUITicket(ticket) {
		return ""
	}
	return ticket
}

func attachUITicketToLocalURLs(urls []webAccessURL, ticket string) []webAccessURL {
	if strings.TrimSpace(ticket) == "" {
		return urls
	}
	out := make([]webAccessURL, len(urls))
	copy(out, urls)
	for i := range out {
		if out[i].Scope == "local" && out[i].Reachable {
			out[i].URL = appendUITicketToURL(out[i].URL, ticket)
			break
		}
	}
	return out
}

func formatSingleWebURL(host string, port int, opts webURLBuildOpts) string {
	path := "/"
	if opts.TerminalMode {
		path = "/terminal"
	}
	q := url.Values{}
	if !opts.NoAuth && !opts.NoToken && opts.Token != "" {
		q.Set("token", opts.Token)
	}
	if opts.PID > 0 {
		q.Set("pid", strconv.FormatUint(uint64(opts.PID), 10))
	}
	hp := host
	if port > 0 {
		hp = net.JoinHostPort(host, strconv.Itoa(port))
	}
	u := &url.URL{
		Scheme:   "http",
		Host:     hp,
		Path:     path,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func isIPv6ULA(ip net.IP) bool {
	if ip == nil || ip.To4() != nil || len(ip) != net.IPv6len {
		return false
	}
	return (ip[0] & 0xfe) == 0xfc
}

func addrsNeedTailscaleLookup(addrs []string) bool {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	for _, raw := range addrs {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			host = a
		}
		host = strings.Trim(strings.TrimSpace(host), "[]")
		if host == "" {
			return true
		}
		ip := net.ParseIP(host)
		if ip == nil {
			continue
		}
		if ip.IsUnspecified() {
			return true
		}
		if v4 := ip.To4(); v4 != nil && cgnat != nil && cgnat.Contains(v4) {
			return true
		}
	}
	return false
}

func buildWebAccessURLs(opts webURLBuildOpts) []webAccessURL {
	tsIP := ""
	if addrsNeedTailscaleLookup(opts.Addrs) {
		tsIP = detectTailscaleIPv4()
	}
	var lanIPs []string
	if opts.AllowLAN {
		for _, c := range detectLANIPv4Candidates() {
			if c.IP != "" {
				lanIPs = append(lanIPs, c.IP)
			}
		}
	}
	return buildWebAccessURLsWithEnv(opts, tsIP, lanIPs)
}

func buildWebAccessURLsWithEnv(opts webURLBuildOpts, tsIP string, lanIPs []string) []webAccessURL {
	out := make([]webAccessURL, 0)
	seen := make(map[string]bool)
	add := func(entry webAccessURL) {
		if entry.URL == "" || seen[entry.URL] {
			return
		}
		seen[entry.URL] = true
		out = append(out, entry)
	}

	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")

	addrs := opts.Addrs
	if len(addrs) == 0 && opts.Port > 0 {
		addrs = []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port))}
	}

	for _, rawAddr := range addrs {
		a := strings.TrimSpace(rawAddr)
		if a == "" {
			continue
		}
		host, portStr, err := net.SplitHostPort(a)
		p := opts.Port
		if err == nil {
			if parsedP, perr := strconv.Atoi(portStr); perr == nil && parsedP > 0 {
				p = parsedP
			}
		} else {
			host = strings.Trim(a, "[]")
		}
		host = strings.Trim(strings.TrimSpace(host), "[]")
		if host == "" {
			host = "0.0.0.0"
		}
		ip := net.ParseIP(host)

		if ip != nil && ip.IsUnspecified() {
			add(webAccessURL{
				Scope:     "local",
				Label:     "本机",
				URL:       formatSingleWebURL("127.0.0.1", p, opts),
				Reachable: true,
			})
			if tsIP != "" {
				add(webAccessURL{
					Scope:     "tailscale",
					Label:     "Tailscale",
					URL:       formatSingleWebURL(tsIP, p, opts),
					Reachable: true,
				})
			}
			if opts.AllowLAN {
				addedLAN := 0
				for _, lip := range lanIPs {
					if addedLAN >= 3 {
						break
					}
					parsedL := net.ParseIP(strings.TrimSpace(lip))
					if parsedL == nil {
						continue
					}
					v4 := parsedL.To4()
					if v4 == nil || !v4.IsPrivate() {
						continue
					}
					add(webAccessURL{
						Scope:     "lan",
						Label:     "局域网",
						URL:       formatSingleWebURL(v4.String(), p, opts),
						Reachable: true,
					})
					addedLAN++
				}
			}
			continue
		}

		if strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
			cleanHost := host
			if ip != nil {
				cleanHost = ip.String()
			}
			add(webAccessURL{
				Scope:     "local",
				Label:     "本机",
				URL:       formatSingleWebURL(cleanHost, p, opts),
				Reachable: true,
			})
			continue
		}

		if ip != nil {
			if v4 := ip.To4(); v4 != nil {
				if cgnat != nil && cgnat.Contains(v4) {
					if tsIP != "" && v4.String() == tsIP {
						add(webAccessURL{
							Scope:     "tailscale",
							Label:     "Tailscale",
							URL:       formatSingleWebURL(v4.String(), p, opts),
							Reachable: true,
						})
					} else {
						add(webAccessURL{
							Scope:     "tailscale",
							Label:     "Tailscale",
							URL:       formatSingleWebURL(v4.String(), p, opts),
							Reachable: false,
							Note:      "未匹配本机已验证 Tailscale 网卡，访问可能返回 403",
						})
					}
					continue
				}
				if v4.IsPrivate() {
					if opts.AllowLAN {
						add(webAccessURL{
							Scope:     "lan",
							Label:     "局域网",
							URL:       formatSingleWebURL(v4.String(), p, opts),
							Reachable: true,
						})
					} else {
						add(webAccessURL{
							Scope:     "lan",
							Label:     "局域网",
							URL:       formatSingleWebURL(v4.String(), p, opts),
							Reachable: false,
							Note:      "未开启 --allow-lan 将返回 403，请加 --allow-lan 重启服务",
						})
					}
					continue
				}
				add(webAccessURL{
					Scope:     "custom",
					Label:     "监听地址",
					URL:       formatSingleWebURL(v4.String(), p, opts),
					Reachable: false,
					Note:      "非本机/Tailscale/私网地址受访问控制限制",
				})
				continue
			}

			// Non-loopback IPv6 (e.g. ULA fc00::/7 or link-local): rejected by IPv4 RFC1918 --allow-lan gate.
			note := "非环回 IPv6 地址不受 --allow-lan 放行，请优先使用本机或 IPv4 局域网/Tailscale 地址"
			if isIPv6ULA(ip) {
				note = "IPv6 ULA 地址受安全策略限制（仅放行本机环回/Tailscale/IPv4 局域网）"
			}
			add(webAccessURL{
				Scope:     "custom",
				Label:     "IPv6",
				URL:       formatSingleWebURL(ip.String(), p, opts),
				Reachable: false,
				Note:      note,
			})
			continue
		}

		// Non-IP hostname
		add(webAccessURL{
			Scope:     "custom",
			Label:     "监听地址",
			URL:       formatSingleWebURL(host, p, opts),
			Reachable: true,
		})
	}
	return out
}

func pickOpenableWebURL(urls []webAccessURL) (webAccessURL, bool) {
	for _, u := range urls {
		if u.Reachable && u.Scope == "local" {
			return u, true
		}
	}
	for _, u := range urls {
		if u.Reachable {
			return u, true
		}
	}
	return webAccessURL{}, false
}

// readRunningWebInfoReadOnly reads state/web.json without deleting or mutating any files.
func readRunningWebInfoReadOnly() (runningWebInfo, bool) {
	webJSONPath := filepath.Join(stateRootDir(), "web.json")
	raw, err := os.ReadFile(webJSONPath)
	if err != nil {
		return runningWebInfo{}, false
	}
	var info runningWebInfo
	if json.Unmarshal(raw, &info) != nil || info.PID == 0 {
		return runningWebInfo{}, false
	}
	if !isProcessAlive(info.PID) {
		return runningWebInfo{}, false
	}
	return info, true
}

func printWebAccessURLs(w io.Writer, urls []webAccessURL, opts webURLPrintOpts) {
	if opts.TerminalMode {
		fmt.Fprintln(w, "  浏览器终端模式（直达原始终端）：")
	} else {
		fmt.Fprintln(w, "  浏览器对话模式（默认打开即对话，右上角可切终端）：")
	}
	if len(urls) == 0 {
		fmt.Fprintln(w, "    （未检测到可用监听地址）")
		return
	}
	authSuffix := ""
	if opts.NoAuth {
		authSuffix = " (免 Token)"
	} else if opts.RedactedToken {
		authSuffix = " (需 Token 鉴权)"
	}
	for _, u := range urls {
		tag := fmt.Sprintf("[%s]", u.Label)
		extra := authSuffix
		if !u.Reachable {
			if u.Note != "" {
				extra = " [不可直接访问: " + u.Note + "]"
			} else {
				extra = " [不可直接访问]"
			}
		} else if u.Note != "" {
			extra += " (" + u.Note + ")"
		}
		fmt.Fprintf(w, "    %-12s %s%s\n", tag, u.URL, extra)
	}
	if opts.RedactedToken && !opts.NoAuth {
		fmt.Fprintln(w, "  提示：当前已启用 Token 鉴权；运行 iflyterm url --open 一键打开，或 iflyterm url 查看带 Token 完整链接。")
	} else if opts.ShowTermHint && !opts.TerminalMode {
		fmt.Fprintln(w, "  提示：如需直达原始终端，可打开 /terminal 路径（或运行 iflyterm url --terminal）。")
	}
}

func printWebURLUsage(w io.Writer) {
	fmt.Fprintln(w, "用法: iflyterm url [--open] [--terminal] [--current | --pid <wt_pid>] [--no-token] [--json]")
	fmt.Fprintln(w, "  --open            在系统默认浏览器中打开本机对话页")
	fmt.Fprintln(w, "  --terminal        输出/打开原始终端模式路径 (/terminal)")
	fmt.Fprintln(w, "  --current         自动定位当前 iflyterm run 托管终端会话（读 IFLYTERM_WT_PID）")
	fmt.Fprintln(w, "  --pid <wt_pid>    显式定位到指定终端标签 PID（与 --current 互斥）")
	fmt.Fprintln(w, "  --no-token        脱敏输出（不附带 ?token=，适合安装日志或截屏）")
	fmt.Fprintln(w, "  --json            以纯净 JSON 输出（适合脚本解析）")
}

func runWebURLCLI(args []string) int {
	openBrowser := false
	terminalMode := false
	useCurrent := false
	noToken := false
	asJSON := false
	var targetPID uint32
	hasExplicitPID := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			printWebURLUsage(os.Stdout)
			return 0
		case "--open", "-o":
			openBrowser = true
		case "--terminal", "--term":
			terminalMode = true
		case "--current":
			useCurrent = true
		case "--no-token", "--redact":
			noToken = true
		case "--json":
			asJSON = true
		case "--pid":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "错误：--pid 需要提供正整数 PID。")
				return 2
			}
			i++
			v, err := strconv.ParseUint(strings.TrimSpace(args[i]), 10, 32)
			if err != nil || v == 0 {
				fmt.Fprintf(os.Stderr, "错误：无效的 --pid 参数: %q\n", args[i])
				return 2
			}
			targetPID = uint32(v)
			hasExplicitPID = true
		default:
			if strings.HasPrefix(args[i], "--pid=") {
				rawVal := strings.TrimSpace(strings.TrimPrefix(args[i], "--pid="))
				v, err := strconv.ParseUint(rawVal, 10, 32)
				if err != nil || v == 0 {
					fmt.Fprintf(os.Stderr, "错误：无效的 --pid 参数: %q\n", rawVal)
					return 2
				}
				targetPID = uint32(v)
				hasExplicitPID = true
				continue
			}
			fmt.Fprintf(os.Stderr, "错误：未知参数: %s\n", args[i])
			printWebURLUsage(os.Stderr)
			return 2
		}
	}

	if useCurrent && hasExplicitPID {
		fmt.Fprintln(os.Stderr, "错误：--current 与 --pid 互斥，请仅指定其中一个。")
		return 2
	}

	if useCurrent {
		if raw := strings.TrimSpace(os.Getenv("IFLYTERM_WT_PID")); raw != "" {
			if v, err := strconv.ParseUint(raw, 10, 32); err == nil && v > 0 {
				targetPID = uint32(v)
			} else {
				fmt.Fprintf(os.Stderr, "[提示] 当前环境变量 IFLYTERM_WT_PID=%q 无效，将打开默认对话首页。\n", raw)
			}
		} else {
			fmt.Fprintln(os.Stderr, "[提示] 当前终端未运行在 iflyterm run 托管环境中，将打开默认对话首页。")
		}
	}

	info, alive := readRunningWebInfoReadOnly()
	if !alive {
		if asJSON {
			b, _ := json.MarshalIndent(map[string]any{
				"running": false,
				"urls":    []webAccessURL{},
			}, "", "  ")
			fmt.Println(string(b))
			return 1
		}
		fmt.Fprintln(os.Stderr, "iFlyTerm Web 服务未运行。请先启动服务：")
		fmt.Fprintln(os.Stderr, "  iflyterm web-daemon start")
		return 1
	}

	effectiveNoAuth := info.NoAuth || info.Token == ""
	redacted := noToken && !effectiveNoAuth
	urls := buildWebAccessURLs(webURLBuildOpts{
		Addrs:        info.Addrs,
		Port:         info.Port,
		Token:        info.Token,
		NoAuth:       effectiveNoAuth,
		AllowLAN:     info.AllowLAN,
		TerminalMode: terminalMode,
		PID:          targetPID,
		NoToken:      noToken,
	})
	// W1-P1-BOOT: When opening or printing non-redacted local chat URL, silently bootstrap a
	// single-use ui_ticket via local admin.json so the desktop browser establishes a verified
	// iflyterm_ui_sid session automatically (falls back cleanly to the plain URL if unavailable).
	if !terminalMode && !redacted {
		if ticket := requestLocalUITicketBootstrap(stateRootDir(), info.Port, info.PID, nil); ticket != "" {
			urls = attachUITicketToLocalURLs(urls, ticket)
		}
	}

	modeStr := "chat"
	if terminalMode {
		modeStr = "terminal"
	}

	if asJSON {
		payload := map[string]any{
			"running":        true,
			"pid":            info.PID,
			"version":        info.Version,
			"no_auth":        effectiveNoAuth,
			"allow_lan":      info.AllowLAN,
			"token_redacted": redacted,
			"mode":           modeStr,
			"urls":           urls,
		}
		if targetPID > 0 {
			payload["target_pid"] = targetPID
		}
		b, _ := json.MarshalIndent(payload, "", "  ")
		fmt.Println(string(b))
	} else {
		printWebAccessURLs(os.Stdout, urls, webURLPrintOpts{
			TerminalMode:  terminalMode,
			NoAuth:        effectiveNoAuth,
			RedactedToken: redacted,
			ShowTermHint:  true,
		})
	}

	if openBrowser {
		// When opening browser directly, include token if auth is enabled (even if --no-token was passed for display).
		openCandidates := urls
		if redacted {
			openCandidates = buildWebAccessURLs(webURLBuildOpts{
				Addrs:        info.Addrs,
				Port:         info.Port,
				Token:        info.Token,
				NoAuth:       effectiveNoAuth,
				AllowLAN:     info.AllowLAN,
				TerminalMode: terminalMode,
				PID:          targetPID,
				NoToken:      false,
			})
		}
		chosen, ok := pickOpenableWebURL(openCandidates)
		if !ok {
			fmt.Fprintln(os.Stderr, "错误：未找到可直接访问的浏览器地址（若仅绑定局域网 IP，请确认已开启 --allow-lan）。")
			return 1
		}
		if !terminalMode && chosen.Scope == "local" && !strings.Contains(chosen.URL, "ui_ticket=") {
			if ticket := requestLocalUITicketBootstrap(stateRootDir(), info.Port, info.PID, nil); ticket != "" {
				chosen.URL = appendUITicketToURL(chosen.URL, ticket)
			}
		}
		if err := validateExternalWebURL(chosen.URL); err != nil {
			fmt.Fprintf(os.Stderr, "错误：目标 URL 校验失败: %v\n", err)
			return 1
		}
		if err := openURLInDefaultBrowser(chosen.URL); err != nil {
			fmt.Fprintf(os.Stderr, "自动打开浏览器失败: %v\n", err)
			if hint := formatOpenBrowserFailureHint(chosen.URL, redacted, asJSON); hint != "" {
				fmt.Fprintln(os.Stderr, hint)
			}
			return 1
		}
		fmt.Fprintf(os.Stderr, "已在默认浏览器打开 (%s)。\n", chosen.Label)
	}
	return 0
}

func formatOpenBrowserFailureHint(chosenURL string, redacted bool, asJSON bool) string {
	if redacted {
		return "请运行 iflyterm url 获取带 Token 的完整链接后手动在浏览器打开。"
	}
	if asJSON {
		return fmt.Sprintf("请手动在浏览器打开: %s", chosenURL)
	}
	return ""
}
