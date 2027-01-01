package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/kegechen/iflyterm/p2p"
	"wt-mirror/internal/relaydir"
	"wt-mirror/internal/relayproto"
)

func readFirstTokenFromFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line, nil
	}
	return "", fmt.Errorf("令牌文件 %s 中没有有效令牌", path)
}

const maxStdinSecretBytes = 16 * 1024

func isStdinTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func readSingleLineFromReader(r io.Reader, errOut io.Writer, isTTY bool, prompt string) (string, error) {
	if r == nil {
		return "", errors.New("标准输入不可用")
	}
	if isTTY {
		if errOut != nil && prompt != "" {
			_, _ = fmt.Fprint(errOut, prompt)
		}
		br := bufio.NewReader(io.LimitReader(r, maxStdinSecretBytes+1))
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if len(line) > maxStdinSecretBytes {
			return "", errors.New("标准输入内容过长（超过 16KB）")
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return "", errors.New("标准输入为空")
		}
		return line, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxStdinSecretBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxStdinSecretBytes {
		return "", errors.New("标准输入内容过长（超过 16KB）")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line != "" {
			return line, nil
		}
	}
	return "", errors.New("标准输入为空")
}

func readSingleLineFromStdinWithPrompt(prompt string) (string, error) {
	return readSingleLineFromReader(os.Stdin, os.Stderr, isStdinTTY(), prompt)
}

func readSingleLineFromStdin() (string, error) {
	return readSingleLineFromStdinWithPrompt("请粘贴内容后按回车: ")
}

func resolveRelayTokenInput(explicitToken, tokenFile string, tokenStdin, prompt bool) (string, error) {
	if tokenStdin {
		return readSingleLineFromStdinWithPrompt("请粘贴中转通行证后按回车: ")
	}
	if tokenFile != "" {
		return readFirstTokenFromFile(tokenFile)
	}
	if env := strings.TrimSpace(os.Getenv("IFLYTERM_RELAY_TOKEN")); env != "" {
		return env, nil
	}
	if env := strings.TrimSpace(os.Getenv("TAILTERM_RELAY_TOKEN")); env != "" {
		return env, nil
	}
	if explicitToken != "" {
		return strings.TrimSpace(explicitToken), nil
	}
	if prompt {
		fmt.Fprint(os.Stderr, "请输入中转访问令牌 (留空跳过): ")
		sc := bufio.NewScanner(os.Stdin)
		if sc.Scan() {
			return strings.TrimSpace(sc.Text()), nil
		}
	}
	return "", nil
}

func runInteractiveDeviceAuth(ctx context.Context, authURL string, qrMode qrDisplayMode) (*DevicePollResp, error) {
	cli := newRelayAuthClient(authURL, nil)
	start, err := cli.DeviceStart(ctx)
	if err != nil {
		return nil, fmt.Errorf("初始化设备授权失败: %w", err)
	}

	cleanCode := relayproto.SanitizeMetadata(start.UserCode, 32)
	cleanURI := relayproto.SanitizeMetadata(start.VerificationURI, 256)
	parsedURI, perr := url.Parse(cleanURI)
	if perr != nil || parsedURI.Host == "" || parsedURI.User != nil ||
		(parsedURI.Scheme != "https" && !(parsedURI.Scheme == "http" && isLoopbackHostname(parsedURI.Hostname()))) {
		return nil, fmt.Errorf("服务端返回的授权链接不安全: %q", cleanURI)
	}

	fmt.Fprintln(os.Stderr, "==========================================")
	fmt.Fprintln(os.Stderr, "  iFlyTerm 官方公网中转首次登录")
	fmt.Fprintln(os.Stderr, "==========================================")
	fmt.Fprintf(os.Stderr, "授权码   : %s\n", cleanCode)
	fmt.Fprintf(os.Stderr, "授权链接 : %s\n", cleanURI)
	fmt.Fprintln(os.Stderr, "任选以下方式完成授权（有效期 10 分钟）：")
	fmt.Fprintln(os.Stderr, "  1) 新用户：用浏览器打开上方链接，登录 GitHub 并给 kegechen/iflyterm 点 Star")
	fmt.Fprintln(os.Stderr, "  2) 已有账号：用已登录的 iFlyTerm 手机 App「扫一扫」直接批准，或在「中转名额管理 → 账号操作」手动输入授权码")
	fmt.Fprintln(os.Stderr, "  3) 有邀请码：按 Ctrl+C 取消，改用 iflyterm pair --relay --invite <邀请码>")
	cleanupQR := presentPairingQR(qrPresentationOptions{
		Out:            os.Stderr,
		ErrOut:         os.Stderr,
		Mode:           qrMode,
		Payload:        cleanURI,
		Title:          "iFlyTerm 官方公网中转首次登录",
		Subtitle:       "已有账号用 iFlyTerm 手机 App「扫一扫」直接批准；新用户用手机或电脑浏览器扫码打开链接完成领取",
		HighlightLabel: "授权码",
		HighlightValue: cleanCode,
		DisplayLink:    cleanURI,
		TermIntro:      "手机扫描下方二维码（已有账号用 iFlyTerm App「扫一扫」直接批准；新用户用浏览器打开）：",
		ReserveRows:    4,
		KeepAlive:      true,
		Ctx:            ctx,
	})
	defer cleanupQR()
	fmt.Fprintln(os.Stderr, "==========================================")
	fmt.Fprintln(os.Stderr, "正在等待授权完成...")

	interval := time.Duration(start.Interval) * time.Second
	if interval < 3*time.Second {
		interval = 5 * time.Second
	}
	deadline := time.Now().Add(time.Duration(start.ExpiresIn) * time.Second)
	if start.ExpiresIn <= 0 {
		deadline = time.Now().Add(10 * time.Minute)
	}

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, perr := cli.DevicePoll(pollCtx, start.DeviceCode)
		cancel()
		if perr != nil {
			var apiErr *AuthAPIError
			if errors.As(perr, &apiErr) && (apiErr.Code == "expired_token" || apiErr.Code == "already_consumed" || apiErr.Status == 403) {
				return nil, perr
			}
			continue
		}
		switch res.Status {
		case "ok":
			if !relayproto.IsPassportToken(res.Passport) {
				return nil, errors.New("服务端返回的通行证格式无效")
			}
			if fp, perr := relayproto.ParseFullPassport(res.Passport); perr != nil || fp.Payload.Scope != relayproto.ScopeFull || time.Now().Unix() >= fp.Payload.EXP {
				return nil, errors.New("服务端返回的通行证无效或已过期")
			}
			fmt.Fprintf(os.Stderr, "[OK] 已领取官方中转通行证（账号=%s, 等级=%s）\n", res.Sub, res.Tier)
			return res, nil
		case "slow_down":
			interval += 2 * time.Second
		case "authorization_pending":
		}
	}
	return nil, errors.New("设备授权超时（10 分钟），请重新执行")
}

func printBoundHostsGuidance(relayURL, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	resp, err := RelayListBindings(ctx, relayURL, token, nil)
	if err != nil || resp == nil {
		fmt.Fprintln(os.Stderr, "提示：可在手机 App「中转名额管理」或执行 iflyterm relay hosts 查看并解绑旧主机。")
		return
	}
	fmt.Fprintln(os.Stderr, "\n当前账号已绑定的主机列表：")
	fmt.Fprintf(os.Stderr, "%-34s %-20s %-6s %-19s\n", "节点ID (node_id)", "主机名", "在线", "最近活跃")
	fmt.Fprintln(os.Stderr, strings.Repeat("-", 84))
	for _, b := range resp.Bindings {
		onStr := "离线"
		if b.Online {
			onStr = "在线"
		}
		lastStr := "-"
		if b.LastSeen > 0 {
			lastStr = time.Unix(b.LastSeen, 0).Local().Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(os.Stderr, "%-34s %-20s %-6s %-19s\n", b.NodeID, b.HostLabel, onStr, lastStr)
	}
	fmt.Fprintln(os.Stderr, "\n解绑任一旧主机后重新运行配对：")
	fmt.Fprintln(os.Stderr, "  iflyterm relay unbind <node_id>")
	fmt.Fprintln(os.Stderr, "  iflyterm pair --relay --wait")
}

type relayPairOptions struct {
	ShowHelp    bool
	RelayURL    string
	RelayToken  string
	TokenFile   string
	TokenStdin  bool
	InviteCode  string
	InviteStdin bool
	AuthURL     string
	TTL         time.Duration
	WaitPair    bool
	AsJSON      bool
	PromptTok   bool
	NoQR        bool
	BrowserQR   bool
	TermQR      bool
}

func (o relayPairOptions) qrMode() qrDisplayMode {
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

func parseRelayPairArgs(args []string, errOut io.Writer) (relayPairOptions, int) {
	if errOut == nil {
		errOut = io.Discard
	}
	opts := relayPairOptions{
		TTL: 5 * time.Minute,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		val := ""
		hasEq := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				val = arg[eq+1:]
				arg = arg[:eq]
				hasEq = true
			}
		}
		nextVal := func(flagName string, rejectDashPrefix bool) (string, bool) {
			var raw string
			if hasEq {
				raw = strings.TrimSpace(val)
			} else {
				if i+1 >= len(args) {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
					return "", false
				}
				if rejectDashPrefix && strings.HasPrefix(args[i+1], "-") {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值（紧跟参数 %q；如值确实以 '-' 开头请使用 %s=<值>）\n", flagName, sanitizeCLIArgForError(args[i+1]), flagName)
					return "", false
				}
				i++
				raw = strings.TrimSpace(args[i])
			}
			if raw == "" {
				fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
				return "", false
			}
			return raw, true
		}
		switch arg {
		case "-h", "--help":
			if hasEq {
				fmt.Fprintf(errOut, "错误：%s 不接受等号赋值\n", arg)
				return relayPairOptions{}, 2
			}
			opts.ShowHelp = true
			return opts, 0
		case "--relay":
			if hasEq {
				fmt.Fprintln(errOut, "错误：--relay 不接受等号赋值")
				return relayPairOptions{}, 2
			}
		case "--json":
			if hasEq {
				fmt.Fprintln(errOut, "错误：--json 不接受等号赋值")
				return relayPairOptions{}, 2
			}
			opts.AsJSON = true
		case "--wait", "-w":
			if hasEq {
				fmt.Fprintf(errOut, "错误：%s 不接受等号赋值\n", arg)
				return relayPairOptions{}, 2
			}
			opts.WaitPair = true
		case "--no-qr":
			if hasEq {
				fmt.Fprintln(errOut, "错误：--no-qr 不接受等号赋值")
				return relayPairOptions{}, 2
			}
			opts.NoQR = true
		case "--browser-qr", "--web-qr":
			if hasEq {
				fmt.Fprintf(errOut, "错误：%s 不接受等号赋值\n", arg)
				return relayPairOptions{}, 2
			}
			opts.BrowserQR = true
		case "--term-qr":
			if hasEq {
				fmt.Fprintln(errOut, "错误：--term-qr 不接受等号赋值")
				return relayPairOptions{}, 2
			}
			opts.TermQR = true
		case "--prompt-token":
			if hasEq {
				fmt.Fprintln(errOut, "错误：--prompt-token 不接受等号赋值")
				return relayPairOptions{}, 2
			}
			opts.PromptTok = true
		case "--token-stdin":
			if hasEq {
				printTokenStdinUsageHint(errOut, "iflyterm pair --relay", "参数 --token-stdin 不接受等号赋值。")
				return relayPairOptions{}, 2
			}
			opts.TokenStdin = true
		case "--invite-stdin":
			if hasEq {
				printSecretStdinUsageHint(errOut, "iflyterm pair --relay", "--invite-stdin", "邀请码", "--invite")
				return relayPairOptions{}, 2
			}
			opts.InviteStdin = true
		case "--relay-url":
			v, ok := nextVal("--relay-url", true)
			if !ok {
				return relayPairOptions{}, 2
			}
			opts.RelayURL = v
		case "--auth-url":
			v, ok := nextVal("--auth-url", true)
			if !ok {
				return relayPairOptions{}, 2
			}
			opts.AuthURL = strings.TrimRight(v, "/")
		case "--relay-token":
			v, ok := nextVal("--relay-token", false)
			if !ok {
				return relayPairOptions{}, 2
			}
			opts.RelayToken = v
		case "--relay-token-file":
			v, ok := nextVal("--relay-token-file", false)
			if !ok {
				return relayPairOptions{}, 2
			}
			opts.TokenFile = v
		case "--invite":
			v, ok := nextVal("--invite", true)
			if !ok {
				return relayPairOptions{}, 2
			}
			opts.InviteCode = v
		case "--ttl":
			v, ok := nextVal("--ttl", true)
			if !ok {
				return relayPairOptions{}, 2
			}
			d, err := time.ParseDuration(v)
			if err != nil || d < 30*time.Second || d > 30*time.Minute {
				fmt.Fprintf(errOut, "错误：--ttl 必须为 30s..30m 之间的时长（收到: %q）\n", sanitizeCLIArgForError(v))
				return relayPairOptions{}, 2
			}
			opts.TTL = d
		default:
			isPositional := !strings.HasPrefix(args[i], "-")
			if isPositional {
				if opts.TokenStdin || hasFlagArg(args[i+1:], "--token-stdin") || looksLikePassportArg(args[i]) {
					printTokenStdinUsageHint(errOut, "iflyterm pair --relay", "检测到多余的位置参数（请勿将通行证/令牌直接作为命令参数传入）。")
					return relayPairOptions{}, 2
				}
				if opts.InviteStdin || hasFlagArg(args[i+1:], "--invite-stdin") {
					printSecretStdinUsageHint(errOut, "iflyterm pair --relay", "--invite-stdin", "邀请码", "--invite")
					return relayPairOptions{}, 2
				}
				fmt.Fprintln(errOut, "错误：pair --relay 不接受位置参数（请勿将令牌/邀请码直接作为命令参数传入，运行 iflyterm pair --relay --help 查看用法）")
				return relayPairOptions{}, 2
			}
			fmt.Fprintf(errOut, "错误：未知参数: %q（请检查拼写，或运行 iflyterm pair --relay --help 查看可用参数）\n", sanitizeCLIArgForError(args[i]))
			return relayPairOptions{}, 2
		}
	}
	if (opts.NoQR && (opts.BrowserQR || opts.TermQR)) || (opts.BrowserQR && opts.TermQR) {
		fmt.Fprintln(errOut, "错误：--no-qr、--browser-qr 与 --term-qr 互斥，请仅指定其中一个")
		return relayPairOptions{}, 2
	}
	return opts, 0
}

func runRelayPairCLI(args []string) int {
	opts, rc := parseRelayPairArgs(args, os.Stderr)
	if rc != 0 {
		return rc
	}
	if opts.ShowHelp {
		fmt.Println("用法: iflyterm pair --relay [--invite <邀请码>|--invite-stdin] [--relay-url wss://...] [--auth-url https://...] [--relay-token <令牌>|--relay-token-file <路径>|--token-stdin|--prompt-token] [--ttl 5m] [--wait|-w] [--no-qr|--browser-qr|--term-qr] [--json]")
		return 0
	}

	relayURL := opts.RelayURL
	relayToken := opts.RelayToken
	tokenFile := opts.TokenFile
	tokenStdin := opts.TokenStdin
	inviteCode := opts.InviteCode
	inviteStdin := opts.InviteStdin
	authURL := opts.AuthURL
	ttl := opts.TTL
	waitPair := opts.WaitPair
	asJSON := opts.AsJSON
	promptTok := opts.PromptTok

	if inviteStdin {
		c, err := readSingleLineFromStdinWithPrompt("请粘贴邀请码后按回车: ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取邀请码失败: %v\n", err)
			return 1
		}
		inviteCode = c
	}

	tok, err := resolveRelayTokenInput(relayToken, tokenFile, tokenStdin, promptTok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取中转令牌失败: %v\n", err)
		return 1
	}

	if _, alive := waitLiveAdminInfo(3 * time.Second); !alive {
		fmt.Fprintln(os.Stderr, "错误：iFlyTerm web 守护进程未运行。")
		if runtime.GOOS == "windows" {
			fmt.Fprintln(os.Stderr, "请先启动服务（例如计划任务 iFlyTerm-Web 或 iflyterm web-daemon start，默认启用 Token 安全鉴权），再执行 pair --relay。")
		} else {
			fmt.Fprintln(os.Stderr, "请先启动服务（例如 iflyterm web-daemon start 或 systemd/launchd 服务，默认启用 Token 安全鉴权），再执行 pair --relay。")
		}
		return 1
	}

	existingCfg, _ := loadRelayConfig()
	effAuthURL := authURL
	if effAuthURL == "" {
		effAuthURL = existingCfg.EffectiveAuthURL()
	}

	// 1) Explicit invite code redemption (pre-check custom --relay-url before consuming one-time code)
	if inviteCode != "" {
		if relayURL != "" && !IsOfficialRelayURL(relayURL) {
			fmt.Fprintln(os.Stderr, "错误：--invite 仅适用于官方公网中转，不能与非官方 --relay-url 混用（邀请码未被消费）。")
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		resp, rerr := newRelayAuthClient(effAuthURL, nil).RedeemInvite(ctx, inviteCode)
		cancel()
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "邀请码兑换失败: %v\n", rerr)
			return 1
		}
		if fp, perr := relayproto.ParseFullPassport(resp.Passport); perr != nil || fp.Payload.Scope != relayproto.ScopeFull || time.Now().Unix() >= fp.Payload.EXP {
			fmt.Fprintln(os.Stderr, "邀请码兑换失败: 服务端返回的通行证格式无效或已过期")
			return 1
		}
		tok = resp.Passport
		if relayURL == "" {
			relayURL = relaydir.DefaultOfficialRelayURL
		}
		fmt.Fprintf(os.Stderr, "[OK] 邀请码兑换成功（账号=%s, 等级=%s）\n", resp.Sub, resp.Tier)
	}

	// 2) Official default zero-config device auth when no self-hosted --relay-url and no existing token
	targetRelayURL := relayURL
	if targetRelayURL == "" {
		targetRelayURL = existingCfg.RelayURL
	}
	if targetRelayURL == "" {
		targetRelayURL = relaydir.DefaultOfficialRelayURL
	}
	needDeviceAuth := false
	if tok == "" && existingCfg.RelayToken == "" && relayURL == "" && IsOfficialRelayURL(targetRelayURL) {
		needDeviceAuth = true
	} else if tok == "" && relayproto.IsPassportToken(existingCfg.RelayToken) && IsOfficialRelayURL(targetRelayURL) {
		if fp, perr := relayproto.ParseFullPassport(existingCfg.RelayToken); perr == nil && time.Now().Unix() >= fp.Payload.EXP {
			// Try silent refresh first (in case another device renewed the same sub)
			rctx, rcancel := context.WithTimeout(context.Background(), 8*time.Second)
			if ref, rerr := newRelayAuthClient(effAuthURL, nil).RefreshPassport(rctx, existingCfg.RelayToken); rerr == nil && ref != nil && relayproto.IsPassportToken(ref.Passport) {
				tok = ref.Passport
				fmt.Fprintln(os.Stderr, "[OK] 已从云端同步最新续期通行证。")
			} else {
				fmt.Fprintln(os.Stderr, "[提示] 当前中转通行证已过期，启动重新登录流程...")
				needDeviceAuth = true
			}
			rcancel()
		}
	}

	if needDeviceAuth {
		authQRMode := opts.qrMode()
		if asJSON {
			authQRMode = qrModeNone
		}
		polled, derr := runInteractiveDeviceAuth(context.Background(), effAuthURL, authQRMode)
		if derr != nil {
			fmt.Fprintf(os.Stderr, "官方中转登录失败: %v\n", derr)
			return 1
		}
		tok = polled.Passport
		if relayURL == "" {
			relayURL = relaydir.DefaultOfficialRelayURL
		}
	}

	reqBody := map[string]any{
		"relay_url":   relayURL,
		"relay_token": tok,
		"auth_url":    authURL,
		"ttl_sec":     int(ttl.Seconds()),
	}
	var res PairStartResult
	if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/pair/start", reqBody, &res, 20*time.Second); err != nil {
		fmt.Fprintf(os.Stderr, "启动公网加密中转配对失败: %v\n", err)
		var adminErr *AdminAPIError
		if errors.As(err, &adminErr) && adminErr.Code == "host_limit_reached" {
			effTok := tok
			if effTok == "" {
				effTok = existingCfg.RelayToken
			}
			if effTok != "" {
				printBoundHostsGuidance(targetRelayURL, effTok)
			}
		}
		return 1
	}

	if asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Println("==========================================")
		fmt.Println("  iFlyTerm 公网加密中转（E2EE）一次性配对")
		fmt.Println("==========================================")
		fmt.Printf("中转地址   : %s\n", res.RelayURL)
		fmt.Printf("电脑节点ID : %s\n", res.NodeID)
		fmt.Printf("电脑指纹   : %s\n", shortFingerprint(res.PCFP, 12, 12))
		fmt.Printf("有效期至   : %s（一次性消费，失败 5 次自动作废）\n", res.ExpiresAt.Local().Format("15:04:05"))
		fmt.Printf("授权库路径 : %s\n", authorizedDevicesPath())
		fmt.Printf("配对链接   : %s\n", res.PairURI)
		fmt.Println("（也可复制上方链接，在 App「主机管理与切换 → 粘贴配对链接」一键完成配对）")
		cleanupQR := presentPairingQR(qrPresentationOptions{
			Out:         os.Stdout,
			ErrOut:      os.Stderr,
			Mode:        opts.qrMode(),
			Payload:     res.PairURI,
			Title:       "公网加密中转（E2EE）一次性配对",
			Subtitle:    fmt.Sprintf("打开手机 iFlyTerm App「+ → 扫码添加主机」扫描下方二维码（有效期至 %s，一次性有效）", res.ExpiresAt.Local().Format("15:04:05")),
			DisplayLink: res.PairURI,
			TermIntro:   "使用 iFlyTerm 手机 App「+ → 扫码添加主机」扫描下方二维码：",
			ReserveRows: 4,
			KeepAlive:   waitPair,
		})
		defer cleanupQR()
		fmt.Println("==========================================")
	}

	if !waitPair {
		return 0
	}

	fmt.Fprintln(os.Stderr, "等待手机完成端到端公钥配对中（Ctrl+C 取消等待）...")
	for {
		time.Sleep(1 * time.Second)
		var st PairStatusResult
		if _, err := callRelayAdmin(http.MethodGet, "/admin/relay/pair/status", nil, &st, 5*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "查询配对状态失败: %v\n", err)
			return 1
		}
		if st.Consumed && st.PairedDevice != nil {
			d := st.PairedDevice
			fmt.Fprintf(os.Stderr, "\n[OK] 配对成功！已授权设备：%s (%s) 指纹=%s\n",
				d.DeviceName, d.DeviceID, shortFingerprint(d.DeviceFP, 10, 10))
			return 0
		}
		if st.Locked {
			fmt.Fprintln(os.Stderr, "\n[FAILED] 配对失败次数过多（已锁定作废），请重新执行 pair --relay 生成新配对码。")
			return 1
		}
		if st.Expired || !st.Active {
			fmt.Fprintln(os.Stderr, "\n[EXPIRED] 配对码已过期，请重新执行 pair --relay。")
			return 1
		}
	}
}

func printDevicesUsage(w io.Writer) {
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  iflyterm devices list [--json]     列出所有已配对/已吊销的手机设备")
	fmt.Fprintln(w, "  iflyterm devices revoke <id|fp>    吊销指定设备并立即断开其活跃隧道")
}

func runDevicesCLI(args []string) int {
	if len(args) == 0 {
		printDevicesUsage(os.Stdout)
		return 1
	}
	if hasHelpFlag(args) {
		printDevicesUsage(os.Stdout)
		return 0
	}
	switch args[0] {
	case "list", "ls":
		asJSON := false
		for _, a := range args[1:] {
			if a == "--json" {
				asJSON = true
			}
		}
		var devices []*AuthorizedDevice
		if _, alive := readLiveAdminInfo(); alive {
			var resp struct {
				Devices []*AuthorizedDevice `json:"devices"`
			}
			if _, err := callRelayAdmin(http.MethodGet, "/admin/relay/devices", nil, &resp, 5*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "查询设备列表失败: %v\n", err)
				return 1
			}
			devices = resp.Devices
		} else {
			var err error
			devices, err = loadAuthorizedDevices()
			if err != nil {
				fmt.Fprintf(os.Stderr, "读取授权设备文件失败: %v\n", err)
				return 1
			}
		}
		if asJSON {
			b, _ := json.MarshalIndent(devices, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		fmt.Printf("授权设备文件: %s\n", authorizedDevicesPath())
		if len(devices) == 0 {
			fmt.Println("暂无已配对的公网中转设备。运行 iflyterm pair --relay 开始配对。")
			return 0
		}
		fmt.Printf("%-14s %-8s %-20s %-24s %-19s\n", "设备ID", "状态", "设备名", "SPKI指纹(摘要)", "配对时间")
		fmt.Println(strings.Repeat("-", 90))
		for _, d := range devices {
			st := "已授权"
			if d.Revoked {
				st = "已吊销"
			}
			fpShort := d.DeviceFP
			if len(fpShort) > 20 {
				fpShort = fpShort[:10] + "..." + fpShort[len(fpShort)-8:]
			}
			fmt.Printf("%-14s %-8s %-20s %-24s %-19s\n",
				d.DeviceID, st, d.DeviceName, fpShort, d.PairedAt.Local().Format("2006-01-02 15:04:05"))
		}
		return 0

	case "revoke", "rm":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm devices revoke <device_id|device_fp前缀>")
			return 1
		}
		targetID := strings.TrimSpace(args[1])
		if _, alive := readLiveAdminInfo(); alive {
			var resp struct {
				OK     bool              `json:"ok"`
				Device *AuthorizedDevice `json:"device"`
			}
			if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/devices/revoke", map[string]string{"id": targetID}, &resp, 8*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "吊销失败: %v\n", err)
				return 1
			}
			fmt.Printf("已吊销设备 %s (%s)，并立即断开其所有活跃中转隧道。\n", resp.Device.DeviceID, resp.Device.DeviceName)
			return 0
		}
		// Offline single-writer fallback with OS file lock.
		dev, err := revokeDeviceOffline(targetID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "吊销失败: %v\n", err)
			return 1
		}
		fmt.Printf("已吊销设备 %s (%s)（当前 web 守护进程未运行，已更新 %s）。\n", dev.DeviceID, dev.DeviceName, authorizedDevicesPath())
		return 0

	default:
		fmt.Fprintf(os.Stderr, "未知子命令: devices %s\n", args[0])
		return 1
	}
}

func applyRelayConfigUpdate(cfg RelayConfig, rebind bool) int {
	return applyRelayConfigUpdateWithIO(cfg, rebind, os.Stdout, os.Stderr)
}

func applyRelayConfigUpdateWithIO(cfg RelayConfig, rebind bool, out, errOut io.Writer) int {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		fmt.Fprintf(errOut, "配置被拒绝: %v\n", err)
		return 1
	}
	if _, alive := readLiveAdminInfo(); alive {
		req := map[string]any{
			"enabled":  cfg.Enabled,
			"rebind":   rebind,
			"wait_sec": 10,
		}
		if cfg.RelayURL != "" {
			req["relay_url"] = cfg.RelayURL
		}
		if cfg.RelayToken != "" {
			req["relay_token"] = cfg.RelayToken
		}
		if cfg.AuthURL != "" {
			req["auth_url"] = cfg.AuthURL
		}
		var st RelayStatusSnapshot
		if _, err := callRelayAdmin(http.MethodPost, "/admin/relay/reload", req, &st, 15*time.Second); err != nil {
			fmt.Fprintf(errOut, "热更新配置失败: %v\n", err)
			var adminErr *AdminAPIError
			if errors.As(err, &adminErr) && adminErr.Code == "host_limit_reached" && cfg.RelayToken != "" {
				printBoundHostsGuidance(cfg.EffectiveRelayURL(), cfg.RelayToken)
			}
			return 1
		}
		fmt.Fprintf(out, "已保存并热加载中转配置（enabled=%v, connected=%v, url=%s）\n", st.Enabled, st.Connected, st.RelayURL)
		return 0
	}
	if err := saveRelayConfig(cfg); err != nil {
		fmt.Fprintf(errOut, "保存配置失败: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "已保存到 %s（当前 web 守护进程未运行，下次启动后生效）。\n", relayConfigPath())
	return 0
}

func formatP2PModeLabel(mode string) string {
	switch p2p.Mode(strings.ToLower(strings.TrimSpace(mode))) {
	case p2p.ModeAuto:
		return "自动直连 (auto)"
	case p2p.ModeLANOnly:
		return "仅局域网 (lan_only)"
	case p2p.ModeOff:
		return "已关闭 (off)"
	default:
		return mode
	}
}

func formatP2PNATLabel(nat string) string {
	switch strings.ToLower(strings.TrimSpace(nat)) {
	case p2p.NATCone:
		return "圆锥 NAT (cone)"
	case p2p.NATSymmetric:
		return "对称 NAT (symmetric)"
	case p2p.NATUnknown:
		return "未知 (unknown)"
	default:
		return nat
	}
}

func writeRelayStatusOutput(out io.Writer, st RelayStatusSnapshot, asJSON bool) {
	if out == nil {
		return
	}
	if asJSON {
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Fprintln(out, string(b))
		return
	}
	fmt.Fprintf(out, "中转启用   : %v\n", st.Enabled)
	fmt.Fprintf(out, "在线状态   : %v\n", st.Connected)
	fmt.Fprintf(out, "中转地址   : %s\n", st.RelayURL)
	fmt.Fprintf(out, "电脑节点ID : %s\n", st.NodeID)
	fmt.Fprintf(out, "电脑指纹   : %s\n", st.PCFP)
	if st.PassportSub != "" {
		expStr := time.Unix(st.PassportExp, 0).Local().Format("2006-01-02 15:04")
		fmt.Fprintf(out, "官方账号   : %s (%s, 有效期至 %s)\n", st.PassportSub, st.PassportTier, expStr)
	}
	fmt.Fprintf(out, "活跃会话数 : %d\n", st.ActiveSessions)
	if st.P2PMode != "" {
		fmt.Fprintf(out, "直连加速   : %s\n", formatP2PModeLabel(st.P2PMode))
	}
	if st.ActiveP2PSessions > 0 || (st.Connected && st.P2PMode != "" && st.P2PMode != string(p2p.ModeOff)) {
		fmt.Fprintf(out, "活跃直连   : %d 台设备\n", st.ActiveP2PSessions)
	}
	if st.P2PNATType != "" {
		fmt.Fprintf(out, "NAT 类型   : %s\n", formatP2PNATLabel(st.P2PNATType))
	}
	if st.P2PSTUNServer != "" {
		fmt.Fprintf(out, "STUN 节点  : %s\n", st.P2PSTUNServer)
	}
	fmt.Fprintf(out, "已登记设备 : %d\n", st.DevicesCount)
	if st.LastError != "" {
		fmt.Fprintf(out, "最近错误   : %s\n", st.LastError)
	}
}

func printRelayUsage(w io.Writer) {
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  iflyterm relay status [--json]                                         查看公网中转隧道状态")
	fmt.Fprintln(w, "  iflyterm relay login [--invite <码>|--transfer <码>|--token-stdin]     登录/切换官方中转通行证")
	fmt.Fprintln(w, "  iflyterm relay hosts [--json]                                          查看云端已绑定主机名额")
	fmt.Fprintln(w, "  iflyterm relay unbind <node_id|self>                                   主动解绑指定主机并释放名额")
	fmt.Fprintln(w, "  iflyterm relay transfer                                                生成 5 分钟转移码供其他电脑登录")
	fmt.Fprintln(w, "  iflyterm relay refresh [--invite <码>|--invite-stdin]                  同步续期或用 VIP 邀请码原地升级")
	fmt.Fprintln(w, "  iflyterm relay config --url wss://... [--token-file <f>] [--disable]   保存并热加载自建中转配置")
}

func runRelayCLI(args []string) int {
	if len(args) == 0 {
		printRelayUsage(os.Stdout)
		return 1
	}
	switch args[0] {
	case "-h", "--help", "help":
		printRelayUsage(os.Stdout)
		return 0
	case "status":
		if hasHelpFlag(args[1:]) {
			fmt.Println("用法: iflyterm relay status [--json]")
			return 0
		}
		asJSON := len(args) > 1 && args[1] == "--json"
		var st RelayStatusSnapshot
		if _, alive := readLiveAdminInfo(); alive {
			if _, err := callRelayAdmin(http.MethodGet, "/admin/relay/status", nil, &st, 5*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "查询状态失败: %v\n", err)
				return 1
			}
		} else {
			cfg, _ := loadRelayConfig()
			id, _ := loadOrCreatePCIdentity()
			devs, _ := loadAuthorizedDevices()
			st = RelayStatusSnapshot{
				Enabled:      cfg.Enabled,
				Connected:    false,
				RelayURL:     cfg.RelayURL,
				P2PMode:      string(configuredP2PModeFromEnv()),
				DevicesCount: len(devs),
				LastError:    "iflyterm web daemon not running",
			}
			if id != nil {
				st.NodeID = id.NodeID
				st.PCFP = id.SPKIFP
			}
			if relayproto.IsPassportToken(cfg.RelayToken) {
				if fp, err := relayproto.ParseFullPassport(cfg.RelayToken); err == nil {
					st.PassportSub = fp.Payload.Sub
					st.PassportTier = fp.Payload.Tier
					st.PassportExp = fp.Payload.EXP
				}
			}
		}
		writeRelayStatusOutput(os.Stdout, st, asJSON)
		return 0

	case "login":
		return runRelayLoginCLI(args[1:], os.Stdout, os.Stderr)

	case "hosts":
		if hasHelpFlag(args[1:]) {
			fmt.Println("用法: iflyterm relay hosts [--json]")
			return 0
		}
		asJSON := len(args) > 1 && args[1] == "--json"
		cfg, err := loadRelayConfig()
		if err != nil || cfg.RelayToken == "" {
			fmt.Fprintln(os.Stderr, "尚未配置中转通行证，请先执行 iflyterm relay login。")
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		resp, err := RelayListBindings(ctx, cfg.EffectiveRelayURL(), cfg.RelayToken, nil)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "查询云端绑定主机失败: %v\n", err)
			return 1
		}
		if asJSON {
			b, _ := json.MarshalIndent(resp, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		limitStr := "不限"
		if resp.MaxHosts > 0 {
			limitStr = fmt.Sprintf("%d/%d 台", len(resp.Bindings), resp.MaxHosts)
		}
		fmt.Printf("账号: %s | 等级: %s | 已绑定: %s\n", resp.Sub, resp.Tier, limitStr)
		if len(resp.Bindings) == 0 {
			fmt.Println("当前没有已绑定主机。")
			return 0
		}
		fmt.Printf("%-34s %-20s %-6s %-19s\n", "节点ID (node_id)", "主机名", "在线", "最近活跃")
		fmt.Println(strings.Repeat("-", 84))
		for _, b := range resp.Bindings {
			onStr := "离线"
			if b.Online {
				onStr = "在线"
			}
			lastStr := "-"
			if b.LastSeen > 0 {
				lastStr = time.Unix(b.LastSeen, 0).Local().Format("2006-01-02 15:04:05")
			}
			fmt.Printf("%-34s %-20s %-6s %-19s\n", b.NodeID, b.HostLabel, onStr, lastStr)
		}
		return 0

	case "unbind":
		if hasHelpFlag(args[1:]) {
			fmt.Println("用法: iflyterm relay unbind <node_id|self>")
			return 0
		}
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintln(os.Stderr, "用法: iflyterm relay unbind <node_id|self>")
			return 1
		}
		cfg, err := loadRelayConfig()
		if err != nil || cfg.RelayToken == "" {
			fmt.Fprintln(os.Stderr, "尚未配置中转通行证。")
			return 1
		}
		target := strings.TrimSpace(args[1])
		if strings.EqualFold(target, "self") {
			id, ierr := loadOrCreatePCIdentity()
			if ierr != nil {
				fmt.Fprintf(os.Stderr, "读取本机节点ID失败: %v\n", ierr)
				return 1
			}
			target = id.NodeID
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		resp, uerr := RelayUnbindHost(ctx, cfg.EffectiveRelayURL(), cfg.RelayToken, target, nil)
		cancel()
		if uerr != nil {
			fmt.Fprintf(os.Stderr, "解绑失败: %v\n", uerr)
			return 1
		}
		fmt.Printf("[OK] 已解绑主机 %s（was_bound=%v, kicked_sessions=%d）\n", target, resp.WasBound, resp.KickedSessions)
		return 0

	case "transfer":
		if hasHelpFlag(args[1:]) {
			fmt.Println("用法: iflyterm relay transfer")
			return 0
		}
		cfg, err := loadRelayConfig()
		if err != nil || !relayproto.IsPassportToken(cfg.RelayToken) {
			fmt.Fprintln(os.Stderr, "当前未登录官方 ift1 通行证，请先执行 iflyterm relay login。")
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		resp, derr := newRelayAuthClient(cfg.EffectiveAuthURL(), nil).DelegatePC(ctx, cfg.RelayToken)
		cancel()
		if derr != nil {
			fmt.Fprintf(os.Stderr, "生成跨机转移码失败: %v\n", derr)
			return 1
		}
		fmt.Println("==========================================")
		fmt.Printf("  一次性转移码（%d 秒内有效）: %s\n", resp.ExpiresIn, resp.TransferCode)
		fmt.Println("==========================================")
		fmt.Printf("在另一台电脑运行：\n  iflyterm relay login --transfer %s\n", resp.TransferCode)
		return 0

	case "refresh":
		return runRelayRefreshCLI(args[1:], os.Stdout, os.Stderr)

	case "config":
		if hasHelpFlag(args[1:]) {
			fmt.Println("用法: iflyterm relay config --url wss://... [--auth-url https://...] [--token-file <f>|--token-stdin|--prompt-token|--clear-token] [--disable]")
			return 0
		}
		var (
			relayURL   string
			relayToken string
			tokenFile  string
			tokenStdin bool
			clearToken bool
			authURL    string
			disable    bool
			promptTok  bool
		)
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--disable":
				disable = true
			case "--clear-token":
				clearToken = true
			case "--prompt-token":
				promptTok = true
			case "--token-stdin":
				tokenStdin = true
			case "--url", "--relay-url":
				if i+1 < len(args) {
					relayURL = strings.TrimSpace(args[i+1])
					i++
				}
			case "--auth-url":
				if i+1 < len(args) {
					authURL = strings.TrimRight(strings.TrimSpace(args[i+1]), "/")
					i++
				}
			case "--token", "--relay-token":
				if i+1 < len(args) {
					relayToken = strings.TrimSpace(args[i+1])
					i++
				}
			case "--token-file", "--relay-token-file":
				if i+1 < len(args) {
					tokenFile = strings.TrimSpace(args[i+1])
					i++
				}
			}
		}
		tok, err := resolveRelayTokenInput(relayToken, tokenFile, tokenStdin, promptTok)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取令牌失败: %v\n", err)
			return 1
		}
		cfg, _ := loadRelayConfig()
		cfg.Enabled = !disable
		if relayURL != "" {
			cfg.RelayURL = relayURL
		}
		if clearToken {
			cfg.RelayToken = ""
		} else if tok != "" {
			cfg.RelayToken = tok
		}
		if authURL != "" {
			cfg.AuthURL = authURL
		}
		if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
			fmt.Fprintf(os.Stderr, "配置被拒绝: %v\n", err)
			return 1
		}
		return applyRelayConfigUpdate(cfg, false)

	default:
		fmt.Fprintf(os.Stderr, "未知子命令: relay %s\n", args[0])
		return 1
	}
}

func shortFingerprint(fp string, head, tail int) string {
	if len(fp) <= head+tail+3 {
		return fp
	}
	return fp[:head] + "..." + fp[len(fp)-tail:]
}

type relayLoginOptions struct {
	ShowHelp      bool
	InviteCode    string
	InviteStdin   bool
	TransferCode  string
	TransferStdin bool
	TokenFile     string
	TokenStdin    bool
	RelayURL      string
	AuthURL       string
}

func looksLikePassportArg(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(lower, "ift1.")
}

func looksLikeSensitiveToken(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "ift1.") || strings.Contains(lower, "ift_") ||
		strings.Contains(lower, "ift-") || strings.Contains(lower, "tr-") {
		return true
	}
	if !strings.HasPrefix(trimmed, "-") && len(trimmed) >= 12 {
		return true
	}
	return false
}

func sanitizeCLIArgForError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	if strings.HasPrefix(trimmed, "-") {
		if eq := strings.IndexByte(trimmed, '='); eq > 0 {
			flagPart := trimmed[:eq]
			if looksLikeSensitiveToken(flagPart) {
				return "<token>"
			}
			return relayproto.RedactSecrets(flagPart) + "=<redacted>"
		}
		if looksLikeSensitiveToken(trimmed) {
			return "<token>"
		}
		return relayproto.RedactSecrets(raw)
	}
	if looksLikeSensitiveToken(trimmed) {
		return "<token>"
	}
	return relayproto.RedactSecrets(raw)
}

func hasFlagArg(args []string, name string) bool {
	prefix := name + "="
	for _, a := range args {
		if a == name || strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

func printRelayLoginHelp(out io.Writer) {
	if out == nil {
		return
	}
	fmt.Fprintln(out, "用法:")
	fmt.Fprintln(out, "  iflyterm relay login [选项]")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "说明:")
	fmt.Fprintln(out, "  登录或切换官方公网中转通行证。不带参数直接运行将启动交互式设备授权（推荐）。")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "可用选项:")
	fmt.Fprintln(out, "  --token-stdin                  从标准输入读取中转通行证（按回车立即提交，支持管道）")
	fmt.Fprintln(out, "  --token-file <路径>            从本地文件读取首个有效通行证")
	fmt.Fprintln(out, "  --invite <邀请码>              使用邀请码兑换官方通行证")
	fmt.Fprintln(out, "  --invite-stdin                 从标准输入读取邀请码")
	fmt.Fprintln(out, "  --transfer <转移码>            使用跨机转移码登录")
	fmt.Fprintln(out, "  --transfer-stdin               从标准输入读取转移码")
	fmt.Fprintln(out, "  --url, --relay-url <wss://...> 指定中转服务器地址")
	fmt.Fprintln(out, "  --auth-url <https://...>       指定认证服务地址")
	fmt.Fprintln(out, "  -h, --help                     显示本帮助信息")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "示例:")
	fmt.Fprintln(out, "  # 推荐：无参交互式设备授权（扫码或浏览器授权）")
	fmt.Fprintln(out, "  iflyterm relay login")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  # 通过剪贴板管道传入通行证（避免通行证残留命令历史）")
	fmt.Fprintln(out, "  # Windows PowerShell:")
	fmt.Fprintln(out, "  Get-Clipboard | iflyterm relay login --token-stdin")
	fmt.Fprintln(out, "  # macOS:")
	fmt.Fprintln(out, "  pbpaste | iflyterm relay login --token-stdin")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  # 使用单引号管道传入通行证")
	_, _ = io.WriteString(out, "  printf '%s\\n' '<通行证>' | iflyterm relay login --token-stdin\n")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  # 交互式粘贴通行证（提示后粘贴并按回车即可）")
	fmt.Fprintln(out, "  iflyterm relay login --token-stdin")
}

func printTokenStdinUsageHint(errOut io.Writer, cmdPrefix, reason string) {
	if errOut == nil {
		return
	}
	fmt.Fprintf(errOut, "错误：%s\n", reason)
	fmt.Fprintln(errOut, "--token-stdin 仅从标准输入读取，请不要把通行证拼在命令参数里以免残留命令历史。")
	fmt.Fprintln(errOut, "请改用以下方式之一：")
	fmt.Fprintf(errOut, "  1) 推荐无参交互授权：%s\n", cmdPrefix)
	fmt.Fprintf(errOut, "  2) 交互式粘贴（提示后粘贴并按回车）：%s --token-stdin\n", cmdPrefix)
	fmt.Fprintf(errOut, "  3) Windows PowerShell 剪贴板管道：Get-Clipboard | %s --token-stdin\n", cmdPrefix)
	fmt.Fprintf(errOut, "  4) macOS 剪贴板管道：pbpaste | %s --token-stdin\n", cmdPrefix)
	_, _ = io.WriteString(errOut, "  5) 单引号管道：printf '%s\\n' '<通行证>' | "+cmdPrefix+" --token-stdin\n")
}

func printSecretStdinUsageHint(errOut io.Writer, cmdPrefix, flagName, secretLabel, valueFlag string) {
	if errOut == nil {
		return
	}
	fmt.Fprintf(errOut, "错误：%s 不接受等号赋值或额外位置参数。\n", flagName)
	fmt.Fprintf(errOut, "%s 仅从标准输入读取%s，请不要把%s直接拼在命令参数里以免残留命令历史。\n", flagName, secretLabel, secretLabel)
	fmt.Fprintln(errOut, "请改用以下方式之一：")
	fmt.Fprintf(errOut, "  1) 交互式粘贴（提示后粘贴并按回车）：%s %s\n", cmdPrefix, flagName)
	fmt.Fprintf(errOut, "  2) Windows PowerShell 剪贴板管道：Get-Clipboard | %s %s\n", cmdPrefix, flagName)
	fmt.Fprintf(errOut, "  3) macOS 剪贴板管道：pbpaste | %s %s\n", cmdPrefix, flagName)
	fmt.Fprintf(errOut, "  4) 或显式传参：%s %s <%s>\n", cmdPrefix, valueFlag, secretLabel)
}

func parseRelayLoginArgs(args []string, errOut io.Writer) (relayLoginOptions, int) {
	if errOut == nil {
		errOut = io.Discard
	}
	var opts relayLoginOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		val := ""
		hasEq := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				val = arg[eq+1:]
				arg = arg[:eq]
				hasEq = true
			}
		}
		nextVal := func(flagName string, rejectDashPrefix bool) (string, bool) {
			var raw string
			if hasEq {
				raw = strings.TrimSpace(val)
			} else {
				if i+1 >= len(args) {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
					return "", false
				}
				if rejectDashPrefix && strings.HasPrefix(args[i+1], "-") {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值（紧跟参数 %q；如值确实以 '-' 开头请使用 %s=<值>）\n", flagName, sanitizeCLIArgForError(args[i+1]), flagName)
					return "", false
				}
				i++
				raw = strings.TrimSpace(args[i])
			}
			if raw == "" {
				fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
				return "", false
			}
			return raw, true
		}

		switch arg {
		case "-h", "--help":
			if hasEq {
				fmt.Fprintf(errOut, "错误：%s 不接受等号赋值\n", arg)
				return relayLoginOptions{}, 2
			}
			opts.ShowHelp = true
			return opts, 0
		case "--token-stdin":
			if hasEq {
				printTokenStdinUsageHint(errOut, "iflyterm relay login", "参数 --token-stdin 不接受等号赋值。")
				return relayLoginOptions{}, 2
			}
			opts.TokenStdin = true
		case "--token", "--relay-token":
			printTokenStdinUsageHint(errOut, "iflyterm relay login", fmt.Sprintf("不支持通过 %s 参数直接传入通行证。", arg))
			return relayLoginOptions{}, 2
		case "--invite-stdin":
			if hasEq {
				printSecretStdinUsageHint(errOut, "iflyterm relay login", "--invite-stdin", "邀请码", "--invite")
				return relayLoginOptions{}, 2
			}
			opts.InviteStdin = true
		case "--transfer-stdin":
			if hasEq {
				printSecretStdinUsageHint(errOut, "iflyterm relay login", "--transfer-stdin", "转移码", "--transfer")
				return relayLoginOptions{}, 2
			}
			opts.TransferStdin = true
		case "--invite":
			v, ok := nextVal("--invite", true)
			if !ok {
				return relayLoginOptions{}, 2
			}
			opts.InviteCode = v
		case "--transfer":
			v, ok := nextVal("--transfer", true)
			if !ok {
				return relayLoginOptions{}, 2
			}
			opts.TransferCode = v
		case "--token-file":
			v, ok := nextVal("--token-file", false)
			if !ok {
				return relayLoginOptions{}, 2
			}
			opts.TokenFile = v
		case "--url", "--relay-url":
			v, ok := nextVal(arg, true)
			if !ok {
				return relayLoginOptions{}, 2
			}
			opts.RelayURL = v
		case "--auth-url":
			v, ok := nextVal("--auth-url", true)
			if !ok {
				return relayLoginOptions{}, 2
			}
			opts.AuthURL = strings.TrimRight(v, "/")
		default:
			isPositional := !strings.HasPrefix(args[i], "-")
			if isPositional {
				if opts.TokenStdin || hasFlagArg(args[i+1:], "--token-stdin") || looksLikePassportArg(args[i]) {
					printTokenStdinUsageHint(errOut, "iflyterm relay login", "检测到多余的位置参数（请勿将通行证直接作为命令参数传入）。")
					return relayLoginOptions{}, 2
				}
				if opts.InviteStdin || hasFlagArg(args[i+1:], "--invite-stdin") {
					printSecretStdinUsageHint(errOut, "iflyterm relay login", "--invite-stdin", "邀请码", "--invite")
					return relayLoginOptions{}, 2
				}
				if opts.TransferStdin || hasFlagArg(args[i+1:], "--transfer-stdin") {
					printSecretStdinUsageHint(errOut, "iflyterm relay login", "--transfer-stdin", "转移码", "--transfer")
					return relayLoginOptions{}, 2
				}
				fmt.Fprintln(errOut, "错误：relay login 不接受位置参数（请勿将通行证/邀请码直接作为命令参数传入，运行 iflyterm relay login --help 查看用法）")
				return relayLoginOptions{}, 2
			}
			fmt.Fprintf(errOut, "错误：未知参数: %q（请检查拼写，或运行 iflyterm relay login --help 查看可用参数）\n", sanitizeCLIArgForError(args[i]))
			return relayLoginOptions{}, 2
		}
	}

	sources := 0
	if opts.TokenStdin {
		sources++
	}
	if opts.TokenFile != "" {
		sources++
	}
	if opts.InviteStdin {
		sources++
	}
	if opts.InviteCode != "" {
		sources++
	}
	if opts.TransferStdin {
		sources++
	}
	if opts.TransferCode != "" {
		sources++
	}
	if sources > 1 {
		fmt.Fprintln(errOut, "错误：每次登录只能指定一种凭证来源（--token-stdin / --token-file / --invite / --invite-stdin / --transfer / --transfer-stdin），请勿混用。")
		return relayLoginOptions{}, 2
	}

	return opts, 0
}

func runRelayLoginCLI(args []string, out, errOut io.Writer) int {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	opts, rc := parseRelayLoginArgs(args, errOut)
	if rc != 0 {
		return rc
	}
	if opts.ShowHelp {
		printRelayLoginHelp(out)
		return 0
	}

	cfg, _ := loadRelayConfig()
	if opts.AuthURL != "" {
		cfg.AuthURL = opts.AuthURL
	}
	effAuth := cfg.EffectiveAuthURL()
	var newTok string
	var err error
	inviteCode := opts.InviteCode
	transferCode := opts.TransferCode
	switch {
	case opts.TokenStdin:
		newTok, err = readSingleLineFromStdinWithPrompt("请粘贴中转通行证后按回车: ")
	case opts.TokenFile != "":
		newTok, err = readFirstTokenFromFile(opts.TokenFile)
	case opts.InviteStdin || inviteCode != "":
		if opts.InviteStdin {
			inviteCode, err = readSingleLineFromStdinWithPrompt("请粘贴邀请码后按回车: ")
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			resp, rerr := newRelayAuthClient(effAuth, nil).RedeemInvite(ctx, inviteCode)
			cancel()
			if rerr != nil {
				err = rerr
			} else if fp, perr := relayproto.ParseFullPassport(resp.Passport); perr != nil || fp.Payload.Scope != relayproto.ScopeFull || time.Now().Unix() >= fp.Payload.EXP {
				err = errors.New("服务端返回的通行证无效或已过期")
			} else {
				newTok = resp.Passport
				fmt.Fprintf(out, "[OK] 邀请码兑换成功（账号=%s, 等级=%s）\n", resp.Sub, resp.Tier)
			}
		}
	case opts.TransferStdin || transferCode != "":
		if opts.TransferStdin {
			transferCode, err = readSingleLineFromStdinWithPrompt("请粘贴转移码后按回车: ")
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			resp, rerr := newRelayAuthClient(effAuth, nil).RedeemTransfer(ctx, transferCode)
			cancel()
			if rerr != nil {
				err = rerr
			} else if fp, perr := relayproto.ParseFullPassport(resp.Passport); perr != nil || fp.Payload.Scope != relayproto.ScopeFull || time.Now().Unix() >= fp.Payload.EXP {
				err = errors.New("服务端返回的通行证无效或已过期")
			} else {
				newTok = resp.Passport
				fmt.Fprintf(out, "[OK] 转移码登录成功（账号=%s, 等级=%s）\n", resp.Sub, resp.Tier)
			}
		}
	default:
		polled, derr := runInteractiveDeviceAuth(context.Background(), effAuth, qrModeAuto)
		if derr != nil {
			err = derr
		} else {
			newTok = polled.Passport
		}
	}
	if err != nil {
		fmt.Fprintf(errOut, "登录失败: %v\n", err)
		return 1
	}
	if relayproto.IsPassportToken(newTok) {
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = newRelayAuthClient(effAuth, nil).SyncDirectory(dctx)
		dcancel()
	}
	cfg.Enabled = true
	cfg.RelayToken = newTok
	if opts.RelayURL != "" {
		cfg.RelayURL = opts.RelayURL
	} else if cfg.RelayURL == "" || (relayproto.IsPassportToken(newTok) && !IsOfficialRelayURL(cfg.RelayURL)) {
		cfg.RelayURL = relaydir.DefaultOfficialRelayURL
	}
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		fmt.Fprintf(errOut, "配置被拒绝: %v\n", err)
		return 1
	}
	return applyRelayConfigUpdate(cfg, true)
}

type relayRefreshOptions struct {
	ShowHelp    bool
	InviteCode  string
	InviteStdin bool
	AuthURL     string
}

func printRelayRefreshHelp(out io.Writer) {
	if out == nil {
		return
	}
	fmt.Fprintln(out, "用法:")
	fmt.Fprintln(out, "  iflyterm relay refresh [选项]")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "说明:")
	fmt.Fprintln(out, "  向官方认证服务同步续期当前通行证；传入 VIP 邀请码可在原账号（含 GitHub 免费账号）上原地升级 VIP，无需重新配对。")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "可用选项:")
	fmt.Fprintln(out, "  --invite <邀请码>        使用邀请码原账号续期，或将免费账号原地升级为 VIP")
	fmt.Fprintln(out, "  --invite-stdin           从标准输入读取邀请码（避免残留命令历史）")
	fmt.Fprintln(out, "  --auth-url <https://...> 指定认证服务地址")
	fmt.Fprintln(out, "  -h, --help               显示本帮助信息")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "示例:")
	fmt.Fprintln(out, "  iflyterm relay refresh")
	fmt.Fprintln(out, "  iflyterm relay refresh --invite IFT-XXXX-XXXX-XXXX-XXXX")
	fmt.Fprintln(out, "  # Windows PowerShell:")
	fmt.Fprintln(out, "  Get-Clipboard | iflyterm relay refresh --invite-stdin")
	fmt.Fprintln(out, "  # macOS:")
	fmt.Fprintln(out, "  pbpaste | iflyterm relay refresh --invite-stdin")
	fmt.Fprintln(out, "  # Linux / 通用管道:")
	_, _ = io.WriteString(out, "  printf '%s\\n' '<邀请码>' | iflyterm relay refresh --invite-stdin\n")
}

func parseRelayRefreshArgs(args []string, errOut io.Writer) (relayRefreshOptions, int) {
	if errOut == nil {
		errOut = io.Discard
	}
	var opts relayRefreshOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		val := ""
		hasEq := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				val = arg[eq+1:]
				arg = arg[:eq]
				hasEq = true
			}
		}
		nextVal := func(flagName string) (string, bool) {
			var raw string
			if hasEq {
				raw = strings.TrimSpace(val)
			} else {
				if i+1 >= len(args) {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
					return "", false
				}
				if strings.HasPrefix(args[i+1], "-") {
					fmt.Fprintf(errOut, "错误：%s 缺少参数值（紧跟参数 %q；如值确实以 '-' 开头请使用 %s=<值>）\n", flagName, sanitizeCLIArgForError(args[i+1]), flagName)
					return "", false
				}
				i++
				raw = strings.TrimSpace(args[i])
			}
			if raw == "" {
				fmt.Fprintf(errOut, "错误：%s 缺少参数值\n", flagName)
				return "", false
			}
			return raw, true
		}

		switch arg {
		case "-h", "--help":
			if hasEq {
				fmt.Fprintf(errOut, "错误：%s 不接受等号赋值\n", arg)
				return relayRefreshOptions{}, 2
			}
			opts.ShowHelp = true
			return opts, 0
		case "--invite-stdin":
			if hasEq {
				printSecretStdinUsageHint(errOut, "iflyterm relay refresh", "--invite-stdin", "邀请码", "--invite")
				return relayRefreshOptions{}, 2
			}
			opts.InviteStdin = true
		case "--invite":
			v, ok := nextVal("--invite")
			if !ok {
				return relayRefreshOptions{}, 2
			}
			opts.InviteCode = v
		case "--auth-url":
			v, ok := nextVal("--auth-url")
			if !ok {
				return relayRefreshOptions{}, 2
			}
			opts.AuthURL = strings.TrimRight(v, "/")
		default:
			isPositional := !strings.HasPrefix(args[i], "-")
			if isPositional {
				if opts.InviteStdin || hasFlagArg(args[i+1:], "--invite-stdin") {
					printSecretStdinUsageHint(errOut, "iflyterm relay refresh", "--invite-stdin", "邀请码", "--invite")
					return relayRefreshOptions{}, 2
				}
				fmt.Fprintln(errOut, "错误：relay refresh 不接受位置参数（请勿将邀请码直接作为位置参数传入，运行 iflyterm relay refresh --help 查看用法）")
				return relayRefreshOptions{}, 2
			}
			fmt.Fprintf(errOut, "错误：未知参数: %q（请检查拼写，或运行 iflyterm relay refresh --help 查看可用参数）\n", sanitizeCLIArgForError(args[i]))
			return relayRefreshOptions{}, 2
		}
	}
	if opts.InviteStdin && opts.InviteCode != "" {
		fmt.Fprintln(errOut, "错误：--invite 与 --invite-stdin 互斥，请仅指定其中一个。")
		return relayRefreshOptions{}, 2
	}
	return opts, 0
}

func runRelayRefreshCLI(args []string, out, errOut io.Writer) int {
	return runRelayRefreshCLIWithIO(args, os.Stdin, isStdinTTY(), out, errOut)
}

func runRelayRefreshCLIWithIO(args []string, in io.Reader, isTTY bool, out, errOut io.Writer) int {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	opts, rc := parseRelayRefreshArgs(args, errOut)
	if rc != 0 {
		return rc
	}
	if opts.ShowHelp {
		printRelayRefreshHelp(out)
		return 0
	}

	// 先校验本机已登录官方通行证且目标中转地址合法，再读取邀请码或调用认证接口，避免未登录先提示粘贴或非官方地址白烧一次性邀请码
	cfg, err := loadRelayConfig()
	if err != nil || !relayproto.IsPassportToken(cfg.RelayToken) {
		fmt.Fprintln(errOut, "当前未登录官方 ift1 通行证。")
		return 1
	}
	if err := allowPassportForRelayURL(cfg.RelayURL, cfg.RelayToken); err != nil {
		fmt.Fprintf(errOut, "配置被拒绝: %v（邀请码未被消费）\n", err)
		return 1
	}
	var prevSub, prevTier string
	if prevFP, perr := relayproto.ParseFullPassport(cfg.RelayToken); perr == nil {
		prevSub = prevFP.Payload.Sub
		prevTier = prevFP.Payload.Tier
	}

	inviteCode := opts.InviteCode
	if opts.InviteStdin {
		c, rerr := readSingleLineFromReader(in, errOut, isTTY, "请粘贴邀请码后按回车: ")
		if rerr != nil {
			fmt.Fprintf(errOut, "读取邀请码失败: %v\n", rerr)
			return 1
		}
		inviteCode = c
	}

	effAuthURL := cfg.EffectiveAuthURL()
	if opts.AuthURL != "" {
		effAuthURL = opts.AuthURL
	}
	cli := newRelayAuthClient(effAuthURL, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	var resp *PassportIssueResp
	if inviteCode != "" {
		resp, err = cli.RenewInvite(ctx, cfg.RelayToken, inviteCode)
	} else {
		resp, err = cli.RefreshPassport(ctx, cfg.RelayToken)
		if err != nil {
			// Fallback to auto-renew if account hasn't been renewed on another device yet
			if resp2, err2 := cli.AutoRenewPassport(ctx, cfg.RelayToken); err2 == nil {
				resp, err = resp2, nil
			}
		}
	}
	cancel()
	if err != nil {
		fmt.Fprintf(errOut, "刷新通行证失败: %v\n", err)
		return 1
	}
	if resp == nil || !relayproto.IsPassportToken(resp.Passport) {
		fmt.Fprintln(errOut, "刷新通行证失败: 服务端未返回有效通行证")
		return 1
	}
	newFP, perr := relayproto.ParseFullPassport(resp.Passport)
	if perr != nil {
		fmt.Fprintf(errOut, "刷新通行证失败: 返回通行证格式无效 (%v)\n", perr)
		return 1
	}
	if newFP.Payload.Scope != relayproto.ScopeFull {
		fmt.Fprintf(errOut, "刷新通行证失败: 返回通行证权限范围无效 (%s)\n", newFP.Payload.Scope)
		return 1
	}
	if time.Now().Unix() >= newFP.Payload.EXP {
		fmt.Fprintln(errOut, "刷新通行证失败: 服务端返回的通行证已过期")
		return 1
	}
	if prevSub != "" && newFP.Payload.Sub != prevSub {
		fmt.Fprintf(errOut, "刷新通行证失败: 返回通行证账号不匹配（期望 %s，收到 %s）\n", prevSub, newFP.Payload.Sub)
		return 1
	}
	if verr := verifyPassportIssuerIfDirAvailable(resp.Passport); verr != nil {
		fmt.Fprintf(errOut, "刷新通行证失败: 发行方签名校验未通过 (%v)\n", verr)
		return 1
	}

	cfg.RelayToken = resp.Passport
	if rc := applyRelayConfigUpdateWithIO(cfg, false, out, errOut); rc != 0 {
		return rc
	}
	expStr := time.Unix(newFP.Payload.EXP, 0).Local().Format("2006-01-02 15:04")
	if prevSub != "" && prevSub == newFP.Payload.Sub && prevTier != relayproto.TierVIP && newFP.Payload.Tier == relayproto.TierVIP {
		fmt.Fprintf(out, "[OK] 已原地升级为 VIP（账号=%s, 主机名额不限, 有效期至 %s）\n", newFP.Payload.Sub, expStr)
		fmt.Fprintln(out, "提示：原配对关系保持不变；其他已登录电脑执行 iflyterm relay refresh、手机端点击「刷新当前通行证」即可同步 VIP。")
	} else {
		fmt.Fprintf(out, "[OK] 通行证已更新（账号=%s, 等级=%s, 有效期至 %s）\n", newFP.Payload.Sub, newFP.Payload.Tier, expStr)
	}
	return 0
}
