package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	// Busybox multi-call entrypoint for SSH_ASKPASS / GIT_ASKPASS (single space-free executable path).
	if len(os.Args) >= 1 && isAskpassInvocation(os.Args[0]) {
		os.Exit(runAskpassCLI(os.Args[1:]))
	}
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}
	// Ultra-fast path for CLI lifecycle hooks, askpass, and peer IPC: bypass startup guard and
	// update re-exec checks so invocations complete immediately with zero state-file contention.
	if os.Args[1] == "hook" && len(os.Args) >= 3 && strings.EqualFold(os.Args[2], "notify") {
		os.Exit(runHookNotify(os.Args[3:]))
	}
	if os.Args[1] == "askpass" {
		os.Exit(runAskpassCLI(os.Args[2:]))
	}
	if os.Args[1] == "peer" {
		os.Exit(runPeerCLI(os.Args[2:]))
	}
	if os.Args[1] == "voice-bridge" {
		os.Exit(runVoiceBridgeCLI(os.Args[2:]))
	}
	if os.Args[1] == "role" {
		os.Exit(runRoleCLI(os.Args[2:]))
	}
	if os.Args[1] == "alias" {
		os.Exit(runAliasCLI(os.Args[2:]))
	}
	var guardDecision startupGuardDecision
	if !isHelpOnlyInvocation(os.Args) {
		guardDecision = evaluateStartupGuard(os.Args)
		maybeApplyStagedUpdateAndReexec(os.Args)
	}
	switch os.Args[1] {
	case "run":
		os.Exit(runMirror(os.Args[2:], guardDecision))
	case "list", "ls":
		if hasHelpFlag(os.Args[2:]) {
			fmt.Println("用法: iflyterm list")
			fmt.Println("  列出当前活跃终端会话")
			os.Exit(0)
		}
		printSessionList(listLiveSessions())
	case "attach", "a":
		os.Exit(runAttach(os.Args[2:]))
	case "detach", "d":
		os.Exit(runDetach(os.Args[2:]))
	case "web":
		os.Exit(runWebServer(os.Args[2:]))
	case "web-daemon":
		os.Exit(runWebDaemon(os.Args[2:]))
	case "url", "web-url":
		os.Exit(runWebURLCLI(os.Args[2:]))
	case "pair":
		os.Exit(runPairInfo(os.Args[2:]))
	case "devices":
		os.Exit(runDevicesCLI(os.Args[2:]))
	case "web-sessions":
		os.Exit(runWebSessionsCLI(os.Args[2:]))
	case "host":
		os.Exit(runHostCLI(os.Args[2:]))
	case "expose":
		os.Exit(runExposeCLI(os.Args[2:]))
	case "relay":
		os.Exit(runRelayCLI(os.Args[2:]))
	case "astudio":
		os.Exit(runAStudioCLI(os.Args[2:]))
	case "hook":
		os.Exit(runHookCLI(os.Args[2:]))
	case "voice":
		os.Exit(runVoiceCLI(os.Args[2:]))
	case "upgrade", "update":
		os.Exit(runUpgradeCLI(os.Args[2:]))
	case "rollback":
		os.Exit(runRollbackCLI(os.Args[2:]))
	case "version", "-v", "--version":
		os.Exit(runVersionCLI())
	case "mcp", "mcp-diag":
		os.Exit(runMCPServer(os.Args[2:]))
	case "doctor":
		os.Exit(runDoctorCLI(os.Args[2:]))
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知命令: %s\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	shellHint := "pwsh.exe"
	if runtime.GOOS != "windows" {
		shellHint = "$SHELL"
	}
	fmt.Printf(`iFlyTerm - 跨平台零入侵终端镜像服务端（支持 Windows / macOS / Linux）

用法:
  iflyterm run [--headless] [--title <名>] [--cwd <目录>] [--] [命令...]  启动镜像 Shell（默认 %s）
  iflyterm list                                                           列出当前活跃终端会话
  iflyterm attach [编号|PID|关键字] [-r] [-s]                             附着到指定会话实时交互（Ctrl+] 后按 d 断开）
  iflyterm detach [PID|关键字|--all] [--all-clients]                      断开本地附着连接（原会话继续在后台运行）
  iflyterm web [--port 7681] [--bind <ip>] [--no-auth] [--allow-lan]      前台启动 Web 与移动端服务
  iflyterm web-daemon start|stop|status [--bind <ip>] [--no-auth] [--allow-lan] 后台启停 Web 与移动端守护服务
  iflyterm url [--open] [--terminal] [--current|--pid <pid>] [--no-token] [--json] 输出或打开浏览器对话模式链接
  iflyterm pair [--direct [--ip <lan_ip>]] [--port 7681] [--no-qr] [--json] 输出 Tailscale 或局域网直连配对二维码与链接
  iflyterm pair --relay [--invite <码>] [--relay-url wss://...] [--wait]  生成零信任 E2EE 公网中转配对链接（默认官方中转）
  iflyterm devices list|revoke <id>                                       查看或吊销已配对手机设备
  iflyterm web-sessions list|revoke <id|--all>                            查看或撤销公网网页授权会话
  iflyterm host list|pair|accept|alias|status|revoke|lockdown [...]       管理跨主机配对关系、别名、连通状态与联邦急停
  iflyterm expose set|list|off|revoke [...]                               管理当前/指定会话的跨主机最小权限暴露策略
  iflyterm relay status|login|hosts|unbind|transfer|refresh|config        管理官方中转通行证、主机名额或自建中转配置
  iflyterm astudio login|status|devices|select|models|model|new|logout    管理 AStudio 远程控制、模型与角色会话
  iflyterm hook install|uninstall|notify [--port 7681]                    安装、移除或触发 CLI 生命周期 Hook
  iflyterm voice setup|reset|sources|import|status|perf|memory [...]      管理语音助手自定义 API、性能埋点与个人长期记忆备份迁移
  iflyterm peer list|send|status [...]                                    查询同机活跃 Agent 会话并执行跨会话协同通信
  iflyterm role list|show|set|clear [...]                                 查询或设置当前/指定会话的角色与写保护策略
  iflyterm alias list|show|set|clear [...]                                查询或设置当前/指定会话的全局唯一别名（@别名）
  iflyterm askpass [提示文案]                                             作为 SSH_ASKPASS/GIT_ASKPASS 桥接手机安全密码输入
  iflyterm doctor [--fix] [--json] [--bundle <路径>]                      全链路 5 项健康自检、安全自愈与脱敏诊断包导出
  iflyterm upgrade [--check] [--stage-only] [--force] [--no-restart]      检查并升级服务端到最新正式版本
  iflyterm rollback [--no-restart] [--no-freeze]                          回退到升级前自动备份的上一个稳定版本
  iflyterm version | --version | -v                                       查看当前服务端版本与待切换更新
`, shellHint)
}

func hasHelpFlag(args []string) bool {
	if len(args) > 0 && strings.EqualFold(strings.TrimSpace(args[0]), "help") {
		return true
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

// isHelpOnlyInvocation detects pure help requests before running startup guard or auto-update
// re-exec, while leaving child-command help flags (e.g. `iflyterm run pwsh --help`) untouched.
func isHelpOnlyInvocation(args []string) bool {
	if len(args) < 2 {
		return true
	}
	sub := strings.ToLower(strings.TrimSpace(args[1]))
	switch sub {
	case "help", "-h", "--help":
		return true
	case "run":
		for i := 2; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				return false
			}
			if a == "-h" || a == "--help" {
				return true
			}
			if a == "--headless" {
				continue
			}
			if (a == "--title" || a == "--cwd") && i+1 < len(args) {
				i++
				continue
			}
			return false
		}
		return false
	default:
		return hasHelpFlag(args[2:])
	}
}

func printRunUsage(w io.Writer) {
	shellHint := "pwsh.exe"
	if runtime.GOOS != "windows" {
		shellHint = "$SHELL"
	}
	fmt.Fprintf(w, `用法: iflyterm run [--headless] [--title <名>] [--cwd <目录>] [--] [命令...]

说明:
  启动镜像 Shell 会话（默认 %s）。
  --headless        无本地控制台后台托管启动
  --title <名>      指定会话标题
  --cwd <目录>      指定初始工作目录
  -h, --help        显示本帮助信息
`, shellHint)
}

func printWebDaemonUsage(w io.Writer) {
	fmt.Fprint(w, `用法: iflyterm web-daemon <start|stop|status> [选项]

子命令:
  start             后台启动 Web 与移动端守护服务（透传 iflyterm web 选项）
  stop              优雅停止运行中的 Web 守护服务
  status            查看当前 Web 守护服务状态与访问地址

常用 start 选项:
  --port, -p <端口>       监听端口（默认 7681）
  --bind, -b <地址>       指定监听 IP
  --no-auth               关闭 Token 鉴权（仅限可信回环/内网）
  --allow-lan             允许同局域网私有 IP 访问
  -h, --help              显示本帮助信息
`)
}

func runMirror(args []string, guardDecision startupGuardDecision) (exitCode int) {
	title := ""
	headless := false
	explicitCwd := ""
	var cmdArgs []string

	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			cmdArgs = args[i+1:]
			break
		}
		if args[i] == "-h" || args[i] == "--help" {
			printRunUsage(os.Stdout)
			return 0
		}
		if args[i] == "--headless" {
			headless = true
			continue
		}
		if args[i] == "--title" && i+1 < len(args) {
			title = args[i+1]
			i++
			continue
		}
		if args[i] == "--cwd" && i+1 < len(args) {
			explicitCwd = args[i+1]
			i++
			continue
		}
		cmdArgs = args[i:]
		break
	}
	if len(cmdArgs) == 0 {
		cmdArgs = defaultShellCmd()
	}

	// Prevent accidental nested wt-mirror loops (except explicit --headless spawns).
	if !headless && os.Getenv("WT_MIRROR_ACTIVE") == "1" {
		unregisterCurrentBootPID()
		return execRawShellPassthrough(cmdArgs, explicitCwd)
	}

	cwd := explicitCwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// Circuit-breaker fallback: if the wrapper version was frozen due to crash loops and
	// could not roll back, bypass wrapping directly into the user's raw shell so tabs never break.
	if guardDecision == guardActionBypassToRawShell && !headless {
		unregisterCurrentBootPID()
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 当前版本已触发熔断冻结，已自动降级直连原始终端（%s），确保会话可用。\n", filepath.Base(cmdArgs[0]))
		return execRawShellPassthrough(cmdArgs, cwd)
	}

	shellName := filepath.Base(cmdArgs[0])
	if title == "" {
		title = shellName
	}

	cols, rows := uint16(120), uint16(32)
	var consoleCtrl *rawConsoleController
	isConsole := false
	restoreConsole := func() {}
	if !headless {
		cols, rows, _ = getConsoleSize()
		consoleCtrl = enterRawConsole()
		isConsole = consoleCtrl.IsConsole()
		restoreConsole = consoleCtrl.Restore
		defer restoreConsole()
		if isConsole {
			fmt.Fprintf(os.Stderr, "\x1b[90m[iFlyTerm %s]\x1b[0m\r\n", currentVersion())
		}
	}

	done := make(chan struct{})
	var closeDoneOnce sync.Once
	closeDone := func() {
		closeDoneOnce.Do(func() { close(done) })
	}
	defer closeDone()

	// Panic safety net: stop health timer first, record crash, auto-freeze/rollback if threshold hit,
	// and fall back to raw shell so the terminal tab remains usable.
	defer func() {
		if r := recover(); r != nil {
			closeDone()
			restoreConsole()
			reason := fmt.Sprintf("panic: %v", r)
			rolledTo, frozen := recordRuntimeCrashAndMaybeRollback("run", reason)
			fmt.Fprintf(os.Stderr, "\r\n[iFlyTerm] 镜像层发生未捕获异常 (%v)", r)
			if rolledTo != "" {
				fmt.Fprintf(os.Stderr, "，已自动冻结当前版本并回退至 %s", rolledTo)
			} else if frozen {
				fmt.Fprintf(os.Stderr, "，已触发崩溃熔断冻结")
			}
			fmt.Fprintln(os.Stderr, "。")
			if !headless {
				fmt.Fprintln(os.Stderr, "[iFlyTerm] 正在降级启动原始终端，确保会话可用...")
				exitCode = execRawShellPassthrough(cmdArgs, cwd)
				return
			}
			exitCode = 1
		}
	}()

	pty, err := startTerminalPTY(cmdArgs, cwd, cols, rows)
	if err != nil {
		restoreConsole()
		if isUserCommandOrCwdError(cmdArgs, explicitCwd, err) {
			unregisterCurrentBootPID()
			fmt.Fprintf(os.Stderr, "[iFlyTerm] 启动命令或工作目录无效: %v\n", err)
			return 1
		}
		rolledTo, _ := recordRuntimeCrashAndMaybeRollback("run", "startTerminalPTY: "+err.Error())
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 启动终端 PTY 失败: %v\n", err)
		if rolledTo != "" {
			fmt.Fprintf(os.Stderr, "[iFlyTerm] 已自动冻结异常版本并回退至 %s。\n", rolledTo)
		}
		if !headless {
			fmt.Fprintln(os.Stderr, "[iFlyTerm] 已自动降级直连原始终端，确保会话可用。")
			return execRawShellPassthrough(cmdArgs, cwd)
		}
		return 1
	}
	defer func() { _ = pty.Close() }()
	if consoleCtrl != nil {
		consoleCtrl.SetProcessRootPID(pty.ChildPID())
	}

	broker, err := newSessionBrokerWithHeadless(pty, title, shellName, cwd, cols, rows, headless)
	if err != nil {
		restoreConsole()
		_ = pty.Close()
		rolledTo, _ := recordRuntimeCrashAndMaybeRollback("run", "newSessionBroker: "+err.Error())
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 启动镜像服务失败: %v\n", err)
		if rolledTo != "" {
			fmt.Fprintf(os.Stderr, "[iFlyTerm] 已自动冻结异常版本并回退至 %s。\n", rolledTo)
		}
		if !headless {
			fmt.Fprintln(os.Stderr, "[iFlyTerm] 已自动降级直连原始终端，确保会话可用。")
			return execRawShellPassthrough(cmdArgs, cwd)
		}
		return 1
	}
	defer broker.Close()

	// Confirm upgrade trial healthy once PTY + broker stay alive past trialConfirmDelay.
	go func() {
		select {
		case <-done:
			return
		case <-time.After(trialConfirmDelay):
			confirmCurrentVersionHealthy()
		}
	}()
	sigCh := make(chan os.Signal, 2)
	notifyTerminateSignals(sigCh)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-done:
			return
		case <-sigCh:
			broker.Close()
			_ = pty.Close()
		}
	}()
	if !headless {
		broker.SetLocalTitleHook(func(t string) {
			if t == "" {
				return
			}
			consoleCtrl.WriteStdout([]byte("\x1b]0;" + t + "\x07"))
		})
		if runtime.GOOS == "windows" {
			broker.SetLocalRestoreHook(func() {
				// Only clear residual right-side ghost columns on the outer Windows desktop
				// terminal when an alternate-screen TUI is active; normal shell screens reflow
				// naturally via ConPTY without wiping visible scrollback/output.
				if broker.InAltScreen() {
					consoleCtrl.WriteStdout([]byte("\x1b[2J\x1b[H"))
				}
			})
		}
	}

	// 1. ConPTY stdout -> local stdout (1:1 raw, unless headless) + non-blocking remote mirror broadcast.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32*1024)
		for {
			n, err := pty.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if !headless {
					consoleCtrl.WriteWithMouseSync(chunk)
				}
				broker.Broadcast(chunk)
			}
			if err != nil {
				return
			}
		}
	}()

	// 2. Local stdin -> ConPTY stdin (1:1 raw passthrough, zero key hijacking).
	if !headless {
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := os.Stdin.Read(buf)
				if n > 0 {
					if werr := broker.WriteLocalInput(buf[:n]); werr != nil {
						return
					}
				}
				if err != nil {
					if err != io.EOF {
						return
					}
					return
				}
			}
		}()
	}

	// 3. Local terminal viewport resize watcher (SIGWINCH on Unix, polling on Windows).
	if isConsole {
		go watchLocalResize(done, cols, rows, func(c, r uint16) {
			broker.OnLocalResize(c, r)
		})
	}

	exitCode = pty.WaitExit()
	closeDone()
	_ = pty.Close()
	// Give output drainer a brief window to flush final bytes cleanly.
	select {
	case <-outDone:
	case <-time.After(1 * time.Second):
	}
	// Normal shell exit (PTY + broker worked cleanly): never count as wrapper crash.
	if exitCode == 0 {
		confirmCurrentVersionHealthy()
	} else {
		unregisterCurrentBootPID()
	}
	return exitCode
}

func runWebDaemon(args []string) int {
	if len(args) == 0 {
		printWebDaemonUsage(os.Stdout)
		return 1
	}
	if hasHelpFlag(args) {
		printWebDaemonUsage(os.Stdout)
		return 0
	}
	webJSONPath := filepath.Join(stateRootDir(), "web.json")
	readWebInfo := func() (pid uint32, port int, addrs []string, token string, noAuth bool, allowLAN bool, ver string, alive bool) {
		raw, err := os.ReadFile(webJSONPath)
		if err != nil {
			return 0, 0, nil, "", false, false, "", false
		}
		var info runningWebInfo
		if json.Unmarshal(raw, &info) != nil || info.PID == 0 {
			return 0, 0, nil, "", false, false, "", false
		}
		if !isProcessAlive(info.PID) {
			return 0, 0, nil, "", false, false, "", false
		}
		return info.PID, info.Port, info.Addrs, info.Token, info.NoAuth, info.AllowLAN, info.Version, true
	}

	printAddrs := func(port int, addrs []string, token string, noAuth bool, allowLAN bool) {
		effectiveNoAuth := noAuth || token == ""
		urls := buildWebAccessURLs(webURLBuildOpts{
			Addrs:    addrs,
			Port:     port,
			Token:    token,
			NoAuth:   effectiveNoAuth,
			AllowLAN: allowLAN,
			NoToken:  true,
		})
		printWebAccessURLs(os.Stdout, urls, webURLPrintOpts{
			NoAuth:        effectiveNoAuth,
			RedactedToken: !effectiveNoAuth,
			ShowTermHint:  true,
		})
	}

	switch args[0] {
	case "status":
		pid, port, addrs, token, noAuth, allowLAN, ver, alive := readWebInfo()
		if !alive {
			fmt.Println("iFlyTerm web 守护进程未运行。")
			return 1
		}
		if ver == "" {
			ver = currentVersion()
		}
		fmt.Printf("iFlyTerm %s web 守护进程运行中 (PID=%d)\n", ver, pid)
		printAddrs(port, addrs, token, noAuth, allowLAN)
		return 0

	case "stop":
		pid, _, _, _, _, _, _, alive := readWebInfo()
		if !alive {
			fmt.Println("iFlyTerm web 守护进程未运行。")
			return 0
		}
		// Prefer graceful shutdown via local admin server so Relay receives WS Close cleanly.
		if _, err := callRelayAdmin("POST", "/admin/shutdown", nil, nil, 2*time.Second); err == nil {
			for i := 0; i < 20; i++ {
				if !isProcessAlive(pid) {
					_ = os.Remove(webJSONPath)
					_ = os.Remove(relayAdminInfoPath())
					fmt.Printf("已优雅停止 iFlyTerm web 守护进程 (PID=%d)。\n", pid)
					return 0
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		if err := terminateSessionProcess(pid); err != nil {
			fmt.Fprintf(os.Stderr, "无法结束进程 %d: %v\n", pid, err)
			return 1
		}
		_ = os.Remove(webJSONPath)
		_ = os.Remove(relayAdminInfoPath())
		fmt.Printf("已停止 web 守护进程 (PID=%d)。\n", pid)
		return 0

	case "start":
		if err := validateNoPlaintextVoiceKeyArg(args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "[voice] %v\n", err)
			return 2
		}
		if pid, port, addrs, token, noAuth, allowLAN, ver, alive := readWebInfo(); alive {
			if ver == "" {
				ver = currentVersion()
			}
			fmt.Printf("iFlyTerm %s web 守护进程已在运行 (PID=%d)\n", ver, pid)
			printAddrs(port, addrs, token, noAuth, allowLAN)
			wantAllowLAN := false
			for _, a := range args[1:] {
				if a == "--allow-lan" {
					wantAllowLAN = true
					break
				}
			}
			if wantAllowLAN != allowLAN {
				fmt.Println("提示：当前运行中的守护进程 --allow-lan 状态与本次请求不一致，请先执行 iflyterm web-daemon stop 再重新 start。")
			}
			return 0
		}
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "无法定位可执行文件: %v\n", err)
			return 1
		}
		subArgs := append([]string{"web"}, args[1:]...)
		logFile, _ := os.OpenFile(filepath.Join(stateRootDir(), "web.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		cmd, err := startDetachedDaemonProcess(func() *exec.Cmd {
			c := exec.Command(exe, subArgs...)
			if logFile != nil {
				c.Stdout = logFile
				c.Stderr = logFile
			}
			return c
		})
		if logFile != nil {
			_ = logFile.Close()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "后台启动失败: %v\n", err)
			return 1
		}
		// Wait briefly for web.json to appear.
		for i := 0; i < 30; i++ {
			time.Sleep(100 * time.Millisecond)
			if pid, port, addrs, token, noAuth, allowLAN, ver, alive := readWebInfo(); alive {
				if ver == "" {
					ver = currentVersion()
				}
				fmt.Printf("已后台启动 iFlyTerm %s web 守护进程 (PID=%d)\n", ver, pid)
				printAddrs(port, addrs, token, noAuth, allowLAN)
				return 0
			}
		}
		fmt.Printf("进程已启动 (PID=%d)，请稍后执行 iflyterm web-daemon status 查看地址。\n", cmd.Process.Pid)
		return 0

	default:
		// Support optional numeric check etc.
		if _, err := strconv.Atoi(strings.TrimSpace(args[0])); err == nil {
			fmt.Println("用法: iflyterm web-daemon start|stop|status [--port 7681]")
		} else {
			fmt.Fprintf(os.Stderr, "未知子命令: %s\n", args[0])
		}
		return 1
	}
}
