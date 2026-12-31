//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func shouldUseDesktopWTSpawn() bool {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("IFLYTERM_SPAWN_MODE")))
	return mode == "wt" || mode == "desktop" || mode == "window"
}

func sanitizeDesktopTabTitle(raw string, pid uint32) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7f || r == ';' || r == '"' {
			continue
		}
		b.WriteRune(r)
	}
	title := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(b.String()), "-"))
	if title == "" {
		return fmt.Sprintf("iFlyTerm #%d", pid)
	}
	runes := []rune(title)
	if len(runes) > 60 {
		title = string(runes[:59]) + "…"
	}
	return title
}

func spawnNewTab(cwd string) (*SessionInfo, error) {
	cwd = resolveSpawnCwd(cwd)

	exe, err := os.Executable()
	if err != nil {
		exe = "iflyterm.exe"
	}
	shellCmd := defaultShellCmd()

	// Optional opt-in: open a visible Windows Terminal tab immediately (will activate WT).
	if shouldUseDesktopWTSpawn() {
		if info, ok := spawnNewDesktopWTTab(exe, cwd, shellCmd); ok {
			return info, nil
		}
	}

	// Default: spawn a silent background headless ConPTY session so creating a new session
	// never activates Windows Terminal or steals foreground focus. Users can surface any
	// background session into a visible Windows Terminal tab on demand via
	// POST /api/sessions/open-terminal or `iflyterm attach -s <pid>`.
	return spawnHeadlessTab(exe, cwd, shellCmd)
}

func spawnNewDesktopWTTab(exe, cwd string, shellCmd []string) (*SessionInfo, bool) {
	wtExe, err := exec.LookPath("wt.exe")
	if err != nil {
		return nil, false
	}
	existing := make(map[uint32]bool)
	for _, s := range listLiveSessions() {
		existing[s.Info.PID] = true
	}

	wtArgs := []string{"-w", "0", "new-tab", "-d", cwd, "--", exe, "run", "--"}
	wtArgs = append(wtArgs, shellCmd...)
	cmd := exec.Command(wtExe, wtArgs...)
	cmd.Env = cleanEnvWithoutMirror()
	if err := cmd.Start(); err != nil {
		return nil, false
	}
	go func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(3200 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		for _, s := range listLiveSessions() {
			if !existing[s.Info.PID] {
				info := s.Info
				return &info, true
			}
		}
	}
	return nil, false
}

func spawnHeadlessTab(exe, cwd string, shellCmd []string) (*SessionInfo, error) {
	existing := make(map[uint32]bool)
	for _, s := range listLiveSessions() {
		existing[s.Info.PID] = true
	}

	hArgs := []string{"run", "--headless", "--cwd", cwd, "--"}
	hArgs = append(hArgs, shellCmd...)
	cleanEnv := cleanEnvWithoutMirror()

	hCmd, err := startDetachedHiddenCmd(func(flags uint32) *exec.Cmd {
		c := exec.Command(exe, hArgs...)
		c.Env = cleanEnv
		c.Stdin = nil
		c.Stdout = nil
		c.Stderr = nil
		configureDetachedDaemonCmdWithFlags(c, flags)
		return c
	})
	if err != nil {
		return nil, fmt.Errorf("启动后台会话失败: %w", err)
	}
	targetPID := uint32(hCmd.Process.Pid)

	exitedCh := make(chan error, 1)
	go func() {
		exitedCh <- hCmd.Wait()
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case werr := <-exitedCh:
			if werr != nil {
				return nil, fmt.Errorf("新会话进程提前退出: %w", werr)
			}
			return nil, fmt.Errorf("新会话进程提前退出")
		case <-time.After(120 * time.Millisecond):
		}
		var reexecCandidate *SessionInfo
		for _, s := range listLiveSessions() {
			if s.Info.PID == targetPID {
				info := s.Info
				return &info, nil
			}
			// If a staged auto-update triggered reexecSupervisedChild, targetPID stays alive
			// as the supervisor parent while the newly launched child registers a new PID.
			if reexecCandidate == nil && !existing[s.Info.PID] && s.Info.Headless && sameCleanDir(s.Info.Cwd, cwd) {
				info := s.Info
				reexecCandidate = &info
			}
		}
		if reexecCandidate != nil {
			return reexecCandidate, nil
		}
	}
	return nil, fmt.Errorf("新会话启动超时，请稍后刷新重试")
}

// openSessionInDesktopTerminal opens a visible desktop terminal tab (Windows Terminal
// preferred, standalone console fallback) attached to an existing live session PID.
// Closing the attached tab detaches cleanly without terminating the underlying session.
func openSessionInDesktopTerminal(info SessionInfo) error {
	if info.PID == 0 {
		return fmt.Errorf("无效的会话 PID")
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "iflyterm.exe"
	}
	pidStr := strconv.FormatUint(uint64(info.PID), 10)
	title := sanitizeDesktopTabTitle(info.Title, info.PID)

	if !strings.Contains(exe, ";") {
		if wtExe, err := exec.LookPath("wt.exe"); err == nil {
			wtArgs := []string{"-w", "0", "new-tab", "--title=" + title, "--", exe, "attach", "--sync-size", pidStr}
			cmd := exec.Command(wtExe, wtArgs...)
			cmd.Env = cleanEnvWithoutMirror()
			if err := cmd.Start(); err == nil {
				go func() { _ = cmd.Wait() }()
				return nil
			}
		}
	}

	// Fallback when Windows Terminal is unavailable: launch a visible console window.
	cmd := exec.Command(exe, "attach", "--sync-size", pidStr)
	cmd.Env = cleanEnvWithoutMirror()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_CONSOLE,
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开桌面终端窗口失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
