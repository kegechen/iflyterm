package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type liveSession struct {
	File SessionFile
	Info SessionInfo
}

func querySessionInfo(sf SessionFile) (SessionInfo, error) {
	conn, err := net.DialTimeout("tcp", sf.Addr, 800*time.Millisecond)
	if err != nil {
		return SessionInfo{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	if err := writeFrame(conn, msgInfoReq, []byte(sf.Token)); err != nil {
		return SessionInfo{}, err
	}
	typ, payload, err := readFrame(conn)
	if err != nil {
		return SessionInfo{}, err
	}
	if typ != msgInfoResp {
		return SessionInfo{}, fmt.Errorf("unexpected response %d", typ)
	}
	var info SessionInfo
	if err := json.Unmarshal(payload, &info); err != nil {
		return SessionInfo{}, err
	}
	return info, nil
}

func listRawLiveSessions() []liveSession {
	files := loadLiveSessionFiles()
	if len(files) == 0 {
		return nil
	}
	results := make([]*liveSession, len(files))
	var wg sync.WaitGroup
	for i, sf := range files {
		wg.Add(1)
		go func(idx int, s SessionFile) {
			defer wg.Done()
			if info, err := querySessionInfo(s); err == nil {
				results[idx] = &liveSession{File: s, Info: info}
			}
		}(i, sf)
	}
	wg.Wait()
	out := make([]liveSession, 0, len(files))
	for _, r := range results {
		if r != nil {
			out = append(out, *r)
		}
	}
	return out
}

func listLiveSessions() []liveSession {
	return filterAttachViewerSessions(listRawLiveSessions())
}

type attachProcCacheEntry struct {
	isAttach  bool
	checkedAt time.Time
}

var (
	attachProcCacheMu sync.Mutex
	attachProcCache   = make(map[uint32]attachProcCacheEntry)
)

const attachProcCacheTTL = 15 * time.Second

func isMirrorBinaryName(name string) bool {
	base := stripExeSuffix(name)
	return base == "iflyterm" || base == "wt-mirror" || base == "tailterm"
}

func splitCmdLineHeadTokens(cmdLine string, maxTokens int) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	inTok := false
	for _, r := range cmdLine {
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if r == '"' || r == '\'' {
			quote = r
			inTok = true
			continue
		}
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
				if maxTokens > 0 && len(out) >= maxTokens {
					return out
				}
			}
			continue
		}
		cur.WriteRune(r)
		inTok = true
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}

// isAttachSubcommandArgs reports whether a mirror CLI process invocation is `attach` / `a`.
func isAttachSubcommandArgs(args []string, cmdLine string) bool {
	sub := ""
	if len(args) >= 2 {
		sub = strings.TrimSpace(args[1])
	} else if cmdLine != "" {
		toks := splitCmdLineHeadTokens(cmdLine, 2)
		if len(toks) >= 2 {
			sub = strings.TrimSpace(toks[1])
		}
	}
	return strings.EqualFold(sub, "attach") || strings.EqualFold(sub, "a")
}

func isAttachProcessCached(pid uint32) bool {
	now := time.Now()
	attachProcCacheMu.Lock()
	if ent, ok := attachProcCache[pid]; ok && now.Sub(ent.checkedAt) < attachProcCacheTTL {
		attachProcCacheMu.Unlock()
		return ent.isAttach
	}
	attachProcCacheMu.Unlock()

	args, _ := queryProcessCommandArgsNative(pid)
	cmdLine := ""
	if len(args) < 2 {
		cmdLine = queryProcessCommandLineNative(pid)
	}
	isAttach := isAttachSubcommandArgs(args, cmdLine)

	attachProcCacheMu.Lock()
	if len(attachProcCache) > 256 {
		attachProcCache = make(map[uint32]attachProcCacheEntry, 32)
	}
	attachProcCache[pid] = attachProcCacheEntry{isAttach: isAttach, checkedAt: now}
	attachProcCacheMu.Unlock()
	return isAttach
}

// filterAttachViewerSessions hides outer `iflyterm run` shell tabs whose sole purpose is
// hosting a nested `iflyterm attach` client attached to another live session. Such outer
// shells otherwise show up as duplicate plain terminals (HasAgy=false) mirroring the target's
// OSC title. Sessions running any live AI agent process are never hidden.
func filterAttachViewerSessions(sessions []liveSession) []liveSession {
	if len(sessions) == 0 {
		return sessions
	}
	procs := snapshotProcesses()
	if len(procs) == 0 {
		return sessions
	}
	return filterAttachViewerSessionsWithProcs(sessions, procs, isAttachProcessCached)
}

func filterAttachViewerSessionsWithProcs(
	sessions []liveSession,
	procs map[uint32]procEntry,
	isAttachFn func(pid uint32) bool,
) []liveSession {
	if len(sessions) == 0 || len(procs) == 0 || isAttachFn == nil {
		return sessions
	}
	children := make(map[uint32][]procEntry, len(procs)/2)
	for _, p := range procs {
		if p.PPID != 0 && p.PPID != p.PID {
			children[p.PPID] = append(children[p.PPID], p)
		}
	}

	out := make([]liveSession, 0, len(sessions))
	for _, s := range sessions {
		wtPID := s.Info.PID
		if wtPID == 0 {
			out = append(out, s)
			continue
		}
		type node struct {
			pid   uint32
			depth int
		}
		queue := []node{{pid: wtPID, depth: 0}}
		visited := map[uint32]bool{wtPID: true}
		hasAgent := false
		var mirrorChildren []uint32

		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if cur.depth >= 12 {
				continue
			}
			for _, ch := range children[cur.pid] {
				if visited[ch.PID] {
					continue
				}
				visited[ch.PID] = true
				if isAgentCandidateProc(ch.Name) {
					hasAgent = true
				}
				if isMirrorBinaryName(ch.Name) {
					mirrorChildren = append(mirrorChildren, ch.PID)
				}
				queue = append(queue, node{pid: ch.PID, depth: cur.depth + 1})
			}
		}

		isNestedAttachViewer := false
		if !hasAgent && len(mirrorChildren) > 0 {
			for _, mpid := range mirrorChildren {
				if isAttachFn(mpid) {
					isNestedAttachViewer = true
					break
				}
			}
		}
		if !isNestedAttachViewer {
			out = append(out, s)
		}
	}
	return out
}

func detectCurrentHostingWTPID(sessions []liveSession, procs map[uint32]procEntry) uint32 {
	sessionPIDs := make(map[uint32]bool, len(sessions))
	for _, s := range sessions {
		if s.Info.PID != 0 {
			sessionPIDs[s.Info.PID] = true
		}
	}
	if len(sessionPIDs) == 0 {
		return 0
	}
	if raw := strings.TrimSpace(os.Getenv("IFLYTERM_WT_PID")); raw != "" {
		if parsed, err := strconv.ParseUint(raw, 10, 32); err == nil && sessionPIDs[uint32(parsed)] {
			return uint32(parsed)
		}
	}
	if len(procs) == 0 {
		return 0
	}
	cur := uint32(os.Getpid())
	visited := make(map[uint32]bool, 16)
	for depth := 0; depth < 16 && cur != 0 && !visited[cur]; depth++ {
		visited[cur] = true
		p, ok := procs[cur]
		if !ok || p.PPID == 0 || p.PPID == cur {
			break
		}
		if sessionPIDs[p.PPID] {
			return p.PPID
		}
		cur = p.PPID
	}
	return 0
}

func filterSelfSessionForAttach(sessions []liveSession, selfWTPID uint32) []liveSession {
	if selfWTPID == 0 || len(sessions) == 0 {
		return sessions
	}
	out := make([]liveSession, 0, len(sessions))
	for _, s := range sessions {
		if s.Info.PID != selfWTPID {
			out = append(out, s)
		}
	}
	return out
}

func formatAgo(t time.Time) string {
	d := time.Since(t)
	if d < time.Second {
		return "刚刚"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds前", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm前", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh前", int(d.Hours()))
}

func printSessionList(sessions []liveSession) {
	if len(sessions) == 0 {
		fmt.Println("当前没有正在镜像的终端会话。请先在本机 Windows Terminal 打开镜像标签页。")
		return
	}
	fmt.Printf("%-4s %-7s %-30s %-10s %-6s %-8s %s\n", "编号", "PID", "终端标题 / 进程", "尺寸", "观看者", "活跃", "工作目录")
	fmt.Println(strings.Repeat("-", 96))
	for i, s := range sessions {
		label := s.Info.Title
		if label == "" || strings.EqualFold(label, s.Info.Shell) {
			label = s.Info.Foreground
		}
		if s.Info.Headless {
			label = "[后台] " + label
		}
		runes := []rune(label)
		if len(runes) > 28 {
			label = string(runes[:27]) + "…"
		}
		fmt.Printf("[%2d] %-7d %-30s %3dx%-3d    %-6d %-8s %s\n",
			i+1,
			s.Info.PID,
			label,
			s.Info.Cols, s.Info.Rows,
			s.Info.Viewers,
			formatAgo(s.Info.LastActivity),
			s.Info.Cwd,
		)
	}
}

type attachEscapeActionKind int

const (
	attachActionSend attachEscapeActionKind = iota
	attachActionDetach
	attachActionToggleReadOnly
	attachActionToggleSyncSize
)

type attachEscapeAction struct {
	Kind attachEscapeActionKind
	Data []byte
}

var ctrlRightBracketCSISeqs = [][]byte{
	[]byte("\x1b[93;5u"),    // Kitty / CSI-u Ctrl+]
	[]byte("\x1b[29;5u"),    // Alternate CSI-u Ctrl+]
	[]byte("\x1b[27;5;93~"), // xterm modifyOtherKeys Ctrl+]
}

// attachEscapeParser decodes local Ctrl+] escape commands (raw 0x1d as well as CSI-u /
// modifyOtherKeys encodings of Ctrl+]) without adding latency to bare Escape keypresses.
type attachEscapeParser struct {
	escPending bool
	csiBuf     []byte
}

func isCtrlBracketCSIPrefix(buf []byte) bool {
	for _, seq := range ctrlRightBracketCSISeqs {
		if len(buf) <= len(seq) && string(seq[:len(buf)]) == string(buf) {
			return true
		}
	}
	return false
}

func isCtrlBracketCSIExact(buf []byte) bool {
	for _, seq := range ctrlRightBracketCSISeqs {
		if len(buf) == len(seq) && string(seq) == string(buf) {
			return true
		}
	}
	return false
}

func (p *attachEscapeParser) Feed(chunk []byte) []attachEscapeAction {
	if len(chunk) == 0 {
		return nil
	}
	var actions []attachEscapeAction
	var out []byte
	flushOut := func() {
		if len(out) > 0 {
			cp := append([]byte(nil), out...)
			actions = append(actions, attachEscapeAction{Kind: attachActionSend, Data: cp})
			out = out[:0]
		}
	}
	handleEscapeCmd := func(ch byte) (stop bool) {
		p.escPending = false
		switch ch {
		case 'd', 'D':
			flushOut()
			actions = append(actions, attachEscapeAction{Kind: attachActionDetach})
			return true
		case 'r', 'R':
			flushOut()
			actions = append(actions, attachEscapeAction{Kind: attachActionToggleReadOnly})
		case 's', 'S':
			flushOut()
			actions = append(actions, attachEscapeAction{Kind: attachActionToggleSyncSize})
		case 0x1d:
			out = append(out, 0x1d)
		default:
			out = append(out, 0x1d, ch)
		}
		return false
	}

	i := 0
	for i < len(chunk) {
		if len(p.csiBuf) > 0 {
			cand := make([]byte, len(p.csiBuf)+1)
			copy(cand, p.csiBuf)
			cand[len(p.csiBuf)] = chunk[i]
			if isCtrlBracketCSIExact(cand) {
				p.csiBuf = p.csiBuf[:0]
				i++
				if p.escPending {
					p.escPending = false
					out = append(out, 0x1d)
				} else {
					p.escPending = true
				}
				continue
			}
			if isCtrlBracketCSIPrefix(cand) {
				p.csiBuf = cand
				i++
				continue
			}
			// Not a Ctrl+] CSI sequence: flush only the previously buffered CSI prefix without
			// consuming chunk[i], so a trailing 0x1d or new ESC[ right after Alt+[ still works.
			buf := append([]byte(nil), p.csiBuf...)
			p.csiBuf = p.csiBuf[:0]
			if p.escPending {
				p.escPending = false
				out = append(out, 0x1d)
			}
			out = append(out, buf...)
			continue
		}

		ch := chunk[i]
		// Only begin buffering an enhanced-keyboard Ctrl+] sequence when "\x1b[" is actually seen
		// in this chunk so a standalone Escape keypress (1-byte 0x1b) is forwarded with zero lag.
		if ch == 0x1b && i+1 < len(chunk) && chunk[i+1] == '[' {
			p.csiBuf = append(p.csiBuf[:0], 0x1b, '[')
			i += 2
			continue
		}

		i++
		if p.escPending {
			if handleEscapeCmd(ch) {
				return actions
			}
			continue
		}
		if ch == 0x1d {
			p.escPending = true
			continue
		}
		out = append(out, ch)
	}
	flushOut()
	return actions
}

func printAttachUsage() {
	fmt.Print(`用法: iflyterm attach [编号|PID|关键字] [选项]

将当前终端实时附着到后台/托管会话（断开时不会终止原会话）。

选项:
  -r, --readonly    以只读模式附着（仅观察输出，不发送键盘输入）
  -s, --sync-size   同步当前窗口尺寸到目标会话（断开时自动恢复原尺寸）
  -h, --help        显示本帮助

附着后的快捷键（先按 Ctrl+] 松开再按对应字母）:
  Ctrl+] d          无损断开（原会话继续在后台运行）
  Ctrl+] r          切换只读 / 交互模式
  Ctrl+] s          切换是否同步终端尺寸
  Ctrl+] Ctrl+]     向会话发送字面 Ctrl+] 控制符

显式命令断开:
  iflyterm detach [PID|关键字|--all]   在附着 Shell 提示符下或另开终端断开本地附着连接
`)
}

func printDetachUsage() {
	fmt.Print(`用法: iflyterm detach [PID|关键字] [选项]

显式断开指定会话（或当前会话）的本地 attach 附着连接，原会话继续在后台运行并自动恢复原终端尺寸。

选项:
  -a, --all          断开所有活跃会话的本地 attach 连接
      --all-clients  同时断开 Web/手机端终端观看连接（默认仅断开 CLI attach 连接）
  -h, --help         显示本帮助

提示:
  - 在已 attach 的普通 Shell 提示符下可直接运行: iflyterm detach
  - 在 TUI（如 agy / vim）内部无法输入 Shell 命令时，请按 Ctrl+] 再按 d，或在另开终端运行: iflyterm detach <PID>
`)
}

func detachSessionClients(sf SessionFile, allClients bool) (int, error) {
	conn, err := net.DialTimeout("tcp", sf.Addr, 1500*time.Millisecond)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	payload, _ := json.Marshal(detachRequest{
		Token:      sf.Token,
		AllClients: allClients,
	})
	if err := writeFrame(conn, msgDetachReq, payload); err != nil {
		return 0, err
	}
	typ, respBytes, err := readFrame(conn)
	if err != nil {
		return 0, err
	}
	if typ == msgAuthErr {
		msg := strings.TrimSpace(string(respBytes))
		if msg == "expected auth" {
			return 0, fmt.Errorf("会话 PID=%d 由旧版服务启动，暂不支持远程 detach 指令；请在附着窗口按 Ctrl+] 再按 d 或关闭附着标签页断开", sf.PID)
		}
		return 0, fmt.Errorf("认证失败: %s", msg)
	}
	if typ != msgDetachResp {
		return 0, fmt.Errorf("意外响应帧 %d", typ)
	}
	var resp detachResponse
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return 0, err
	}
	if !resp.OK {
		return 0, fmt.Errorf("%s", resp.Error)
	}
	return resp.Detached, nil
}

func runDetach(args []string) int {
	detachAll := false
	allClients := false
	target := ""

	for _, a := range args {
		switch a {
		case "-h", "--help":
			printDetachUsage()
			return 0
		case "-a", "--all":
			detachAll = true
		case "--all-clients":
			allClients = true
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "未知选项: %s\n", a)
				printDetachUsage()
				return 2
			}
			if target == "" {
				target = a
			}
		}
	}

	if detachAll && target != "" {
		fmt.Fprintf(os.Stderr, "参数冲突: --all 不能与指定目标 %q 同时使用。\n", target)
		printDetachUsage()
		return 2
	}

	rawSessions := listRawLiveSessions()
	procs := snapshotProcesses()
	selfWTPID := detectCurrentHostingWTPID(rawSessions, procs)
	sessions := filterAttachViewerSessionsWithProcs(rawSessions, procs, isAttachProcessCached)
	if len(sessions) == 0 {
		fmt.Println("当前没有运行中的托管终端会话。")
		return 0
	}

	viewerDesc := "本地附着 (attach) 连接"
	if allClients {
		viewerDesc = "观看者连接"
	}
	hasTargetViewers := func(s liveSession) bool {
		if allClients {
			return s.Info.Viewers > 0
		}
		return s.Info.AttachViewers > 0
	}

	if detachAll {
		totalDetached := 0
		affected := 0
		var firstErr error
		for _, s := range sessions {
			if !hasTargetViewers(s) {
				continue
			}
			n, err := detachSessionClients(s.File, allClients)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[WARN] PID=%d 断开失败: %v\n", s.Info.PID, err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if n > 0 {
				affected++
				totalDetached += n
				fmt.Printf("[OK] 已断开 PID=%d (%s) 的 %d 个%s（原会话保持运行）\n", s.Info.PID, s.Info.Title, n, viewerDesc)
			}
		}
		if affected == 0 && firstErr == nil {
			fmt.Printf("当前没有活跃的%s。\n", viewerDesc)
			return 0
		}
		if affected == 0 && firstErr != nil {
			return 1
		}
		fmt.Printf("完成：共断开 %d 个会话上的 %d 个连接。\n", affected, totalDetached)
		return 0
	}

	var chosen *liveSession
	if target != "" {
		if num, err := strconv.Atoi(target); err == nil {
			for i := range sessions {
				if int(sessions[i].Info.PID) == num {
					chosen = &sessions[i]
					break
				}
			}
			if chosen == nil && num >= 1 && num <= len(sessions) {
				chosen = &sessions[num-1]
			}
		} else {
			low := strings.ToLower(target)
			for i := range sessions {
				if strings.Contains(strings.ToLower(sessions[i].Info.Title), low) ||
					strings.Contains(strings.ToLower(sessions[i].Info.Foreground), low) ||
					strings.Contains(strings.ToLower(sessions[i].Info.Cwd), low) {
					chosen = &sessions[i]
					break
				}
			}
		}
		if chosen == nil {
			fmt.Printf("未找到匹配的会话: %s\n", target)
			printSessionList(sessions)
			return 1
		}
	} else {
		// 1. If executed right inside an attached shell, detach its own attach clients directly.
		// Also include Viewers > 0 so older brokers lacking AttachViewers still receive msgDetachReq
		// and return the actionable upgrade/shortcut hint instead of claiming "none".
		if selfWTPID != 0 {
			for i := range sessions {
				if sessions[i].Info.PID == selfWTPID && (hasTargetViewers(sessions[i]) || sessions[i].Info.Viewers > 0) {
					chosen = &sessions[i]
					break
				}
			}
		}
		// 2. Otherwise inspect sessions that currently have active attach viewers.
		if chosen == nil {
			var attached []liveSession
			for _, s := range sessions {
				if hasTargetViewers(s) {
					attached = append(attached, s)
				}
			}
			if len(attached) == 0 {
				fmt.Printf("当前没有活跃的%s。\n", viewerDesc)
				return 0
			}
			if len(attached) == 1 {
				chosen = &attached[0]
			} else {
				printSessionList(attached)
				fmt.Print("\n请输入要断开附着的会话编号 (直接回车选 1, a 全部断开, q 取消): ")
				reader := bufio.NewReader(os.Stdin)
				line, _ := reader.ReadString('\n')
				line = strings.TrimSpace(line)
				if strings.EqualFold(line, "q") {
					return 0
				}
				if strings.EqualFold(line, "a") {
					return runDetach(append([]string{"--all"}, func() []string {
						if allClients {
							return []string{"--all-clients"}
						}
						return nil
					}()...))
				}
				idx := 1
				if line != "" {
					n, err := strconv.Atoi(line)
					if err != nil || n < 1 || n > len(attached) {
						fmt.Println("无效编号。")
						return 1
					}
					idx = n
				}
				chosen = &attached[idx-1]
			}
		}
	}

	n, err := detachSessionClients(chosen.File, allClients)
	if err != nil {
		fmt.Fprintf(os.Stderr, "断开附着连接失败: %v\n", err)
		return 1
	}
	if n == 0 {
		fmt.Printf("PID=%d (%s) 当前没有活跃的%s。\n", chosen.Info.PID, chosen.Info.Title, viewerDesc)
		return 0
	}
	fmt.Printf("[OK] 已断开 PID=%d (%s) 的 %d 个%s（原会话继续在后台运行）。\n", chosen.Info.PID, chosen.Info.Title, n, viewerDesc)
	return 0
}

func runAttach(args []string) int {
	readOnly := false
	syncSize := false
	target := ""

	for _, a := range args {
		switch a {
		case "-h", "--help":
			printAttachUsage()
			return 0
		case "--readonly", "-r":
			readOnly = true
		case "--sync-size", "-s":
			syncSize = true
		default:
			if !strings.HasPrefix(a, "-") && target == "" {
				target = a
			}
		}
	}

	rawSessions := listRawLiveSessions()
	procs := snapshotProcesses()
	selfWTPID := detectCurrentHostingWTPID(rawSessions, procs)
	if target != "" && selfWTPID != 0 {
		if num, err := strconv.Atoi(target); err == nil && num > 0 && uint32(num) == selfWTPID {
			fmt.Printf("不能附着到当前终端自身 (PID=%d)。\n", selfWTPID)
			return 1
		}
	}
	allSessions := filterAttachViewerSessionsWithProcs(rawSessions, procs, isAttachProcessCached)
	sessions := filterSelfSessionForAttach(allSessions, selfWTPID)
	if len(sessions) == 0 {
		fmt.Println("当前没有可连接的其他终端会话。")
		return 1
	}

	var chosen *liveSession
	if target != "" {
		if num, err := strconv.Atoi(target); err == nil {
			// Try exact PID match first, then 1-based index.
			for i := range sessions {
				if int(sessions[i].Info.PID) == num {
					chosen = &sessions[i]
					break
				}
			}
			if chosen == nil && num >= 1 && num <= len(sessions) {
				chosen = &sessions[num-1]
			}
		} else {
			low := strings.ToLower(target)
			for i := range sessions {
				if strings.Contains(strings.ToLower(sessions[i].Info.Foreground), low) ||
					strings.Contains(strings.ToLower(sessions[i].Info.Cwd), low) ||
					strings.Contains(strings.ToLower(sessions[i].Info.Title), low) {
					chosen = &sessions[i]
					break
				}
			}
		}
		if chosen == nil {
			fmt.Printf("未找到匹配的会话: %s\n", target)
			printSessionList(sessions)
			return 1
		}
	} else if len(sessions) == 1 {
		chosen = &sessions[0]
	} else {
		printSessionList(sessions)
		fmt.Print("\n请输入编号连接 (直接回车选 1, q 退出): ")
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if strings.EqualFold(line, "q") {
			return 0
		}
		idx := 1
		if line != "" {
			n, err := strconv.Atoi(line)
			if err != nil || n < 1 || n > len(sessions) {
				fmt.Println("无效编号。")
				return 1
			}
			idx = n
		}
		chosen = &sessions[idx-1]
	}

	conn, err := net.DialTimeout("tcp", chosen.File.Addr, 3*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "连接会话失败: %v\n", err)
		return 1
	}
	defer conn.Close()

	authPayload, _ := json.Marshal(authRequest{
		Token:    chosen.File.Token,
		ReadOnly: readOnly,
		Client:   "ssh-attach",
	})
	if err := writeFrame(conn, msgAuth, authPayload); err != nil {
		fmt.Fprintf(os.Stderr, "认证发送失败: %v\n", err)
		return 1
	}
	typ, resp, err := readFrame(conn)
	if err != nil || typ != msgAuthOK {
		fmt.Fprintf(os.Stderr, "认证失败: %v (%s)\n", err, string(resp))
		return 1
	}

	var writeMu sync.Mutex
	sendFrame := func(t byte, p []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(conn, t, p)
	}

	modeText := "交互"
	if readOnly {
		modeText = "只读"
	}
	fmt.Printf("\x1b[2J\x1b[H\x1b[90m[iFlyTerm] 已附着 PID=%d (%s) | 模式:%s | 断开: Ctrl+] 再按 d（或另开终端运行 iflyterm detach %d） | 只读: Ctrl+] r | 同步尺寸: Ctrl+] s\x1b[0m\r\n",
		chosen.Info.PID, chosen.Info.Foreground, modeText, chosen.Info.PID)

	done := make(chan struct{})
	readerDone := make(chan struct{})
	var closeOnce sync.Once
	finish := func() {
		closeOnce.Do(func() {
			close(done)
			_ = conn.Close()
		})
	}

	consoleCtrl := enterRawConsole()
	if chosen.Info.ChildPID != 0 {
		consoleCtrl.SetProcessRootPID(chosen.Info.ChildPID)
	} else {
		consoleCtrl.SetProcessRootPID(chosen.Info.PID)
	}
	var syncSizeAtomic atomic.Bool
	syncSizeAtomic.Store(syncSize)
	var restoreOnce sync.Once
	cleanup := func() {
		restoreOnce.Do(func() {
			if syncSizeAtomic.Load() {
				_ = sendFrame(msgRestoreSize, nil)
			}
			finish()
			select {
			case <-readerDone:
			case <-time.After(150 * time.Millisecond):
			}
			consoleCtrl.Restore()
			fmt.Print("\x1b]0;\x07\x1b[0m\r\n[iFlyTerm] 已断开连接（远端终端会话保持运行）。\r\n")
		})
	}
	defer cleanup()

	sendCurrentSize := func() {
		cols, rows, ok := getConsoleSize()
		if !ok {
			return
		}
		var b [4]byte
		binary.BigEndian.PutUint16(b[0:2], cols)
		binary.BigEndian.PutUint16(b[2:4], rows)
		_ = sendFrame(msgResize, b[:])
	}

	if syncSizeAtomic.Load() {
		sendCurrentSize()
	}

	sigCh := make(chan os.Signal, 2)
	notifyTerminateSignals(sigCh)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-done:
		case <-sigCh:
			finish()
		}
	}()

	// Watch local terminal resize when syncSize is active.
	initCols, initRows, _ := getConsoleSize()
	go watchLocalResize(done, initCols, initRows, func(c, r uint16) {
		if !syncSizeAtomic.Load() {
			return
		}
		var b [4]byte
		binary.BigEndian.PutUint16(b[0:2], c)
		binary.BigEndian.PutUint16(b[2:4], r)
		_ = sendFrame(msgResize, b[:])
	})

	// Reader: broker -> local stdout.
	go func() {
		defer close(readerDone)
		defer finish()
		for {
			ftyp, payload, err := readFrame(conn)
			if err != nil {
				return
			}
			if ftyp == msgOut && len(payload) > 0 {
				consoleCtrl.WriteWithMouseSync(payload)
			} else if ftyp == msgRetryState && len(payload) > 0 {
				var st AutoRetryState
				if json.Unmarshal(payload, &st) == nil {
					switch st.Status {
					case "counting":
						consoleCtrl.WriteStdout([]byte(fmt.Sprintf("\x1b]0;⏳ %ds后重试(%d/%d) - iFlyTerm\x07", st.RemainingSec, st.Attempt, st.MaxAttempts)))
					case "retrying":
						consoleCtrl.WriteStdout([]byte(fmt.Sprintf("\x1b]0;↻ 重试中(%d/%d) - iFlyTerm\x07", st.Attempt, st.MaxAttempts)))
					default:
						consoleCtrl.WriteStdout([]byte(fmt.Sprintf("\x1b]0;%s - iFlyTerm\x07", chosen.Info.Title)))
					}
				}
			}
		}
	}()

	// Non-blocking stdin reader goroutine so remote session close exits immediately without waiting for a keypress.
	type stdinChunk struct {
		data []byte
		err  error
	}
	stdinCh := make(chan stdinChunk, 4)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			var cp []byte
			if n > 0 {
				cp = make([]byte, n)
				copy(cp, buf[:n])
			}
			select {
			case stdinCh <- stdinChunk{data: cp, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	// Writer: local stdin -> broker (with Ctrl+] remote-only escape prefix, supporting raw 0x1d & CSI-u).
	var escParser attachEscapeParser
	for {
		select {
		case <-done:
			return 0
		case chMsg := <-stdinCh:
			if len(chMsg.data) > 0 {
				for _, act := range escParser.Feed(chMsg.data) {
					switch act.Kind {
					case attachActionDetach:
						finish()
						return 0
					case attachActionToggleReadOnly:
						readOnly = !readOnly
						var flag byte
						if readOnly {
							flag = 1
							consoleCtrl.WriteStdout([]byte("\r\n\x1b[93m[iFlyTerm] 已切换为只读模式\x1b[0m\r\n"))
						} else {
							consoleCtrl.WriteStdout([]byte("\r\n\x1b[92m[iFlyTerm] 已切换为交互模式\x1b[0m\r\n"))
						}
						_ = sendFrame(msgSetMode, []byte{flag})
					case attachActionToggleSyncSize:
						nextSync := !syncSizeAtomic.Load()
						syncSizeAtomic.Store(nextSync)
						if nextSync {
							sendCurrentSize()
							consoleCtrl.WriteStdout([]byte("\r\n\x1b[96m[iFlyTerm] 已接管终端尺寸（断开自动恢复）\x1b[0m\r\n"))
						} else {
							_ = sendFrame(msgRestoreSize, nil)
							consoleCtrl.WriteStdout([]byte("\r\n\x1b[96m[iFlyTerm] 已恢复远端终端原尺寸\x1b[0m\r\n"))
						}
					case attachActionSend:
						if len(act.Data) > 0 && !readOnly {
							if werr := sendFrame(msgIn, act.Data); werr != nil {
								finish()
								return 0
							}
						}
					}
				}
			}
			if chMsg.err != nil {
				finish()
				return 0
			}
		}
	}
}
