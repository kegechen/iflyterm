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

func runAttach(args []string) int {
	readOnly := false
	syncSize := false
	target := ""

	for _, a := range args {
		switch a {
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
	fmt.Printf("\x1b[2J\x1b[H\x1b[90m[wt-mirror] 已连接 PID=%d (%s) | 模式:%s | 快捷键: Ctrl+] 再按 d断开 / r切换只读 / s切换同步尺寸\x1b[0m\r\n",
		chosen.Info.PID, chosen.Info.Foreground, modeText)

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

	// Writer: local stdin -> broker (with Ctrl+] remote-only escape prefix).
	escPending := false
	for {
		select {
		case <-done:
			return 0
		case chMsg := <-stdinCh:
			if len(chMsg.data) > 0 {
				var toSend []byte
				for _, ch := range chMsg.data {
					if escPending {
						escPending = false
						switch ch {
						case 'd', 'D':
							finish()
							return 0
						case 'r', 'R':
							readOnly = !readOnly
							var flag byte
							if readOnly {
								flag = 1
								consoleCtrl.WriteStdout([]byte("\r\n\x1b[93m[iFlyTerm] 已切换为只读模式\x1b[0m\r\n"))
							} else {
								consoleCtrl.WriteStdout([]byte("\r\n\x1b[92m[iFlyTerm] 已切换为交互模式\x1b[0m\r\n"))
							}
							_ = sendFrame(msgSetMode, []byte{flag})
						case 's', 'S':
							nextSync := !syncSizeAtomic.Load()
							syncSizeAtomic.Store(nextSync)
							if nextSync {
								sendCurrentSize()
								consoleCtrl.WriteStdout([]byte("\r\n\x1b[96m[iFlyTerm] 已接管终端尺寸（断开自动恢复）\x1b[0m\r\n"))
							} else {
								_ = sendFrame(msgRestoreSize, nil)
								consoleCtrl.WriteStdout([]byte("\r\n\x1b[96m[iFlyTerm] 已恢复远端终端原尺寸\x1b[0m\r\n"))
							}
						case 0x1d:
							toSend = append(toSend, 0x1d)
						default:
							toSend = append(toSend, 0x1d, ch)
						}
						continue
					}
					if ch == 0x1d {
						escPending = true
						continue
					}
					toSend = append(toSend, ch)
				}
				if len(toSend) > 0 && !readOnly {
					if werr := sendFrame(msgIn, toSend); werr != nil {
						finish()
						return 0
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
