//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func spawnNewTab(cwd string) (*SessionInfo, error) {
	cwd = resolveSpawnCwd(cwd)

	existing := make(map[uint32]bool)
	for _, s := range listLiveSessions() {
		existing[s.Info.PID] = true
	}

	exe, err := os.Executable()
	if err != nil {
		exe = "iflyterm"
	}
	shellCmd := defaultHeadlessShellCmd()

	hArgs := []string{"run", "--headless", "--cwd", cwd, "--"}
	hArgs = append(hArgs, shellCmd...)
	hCmd := exec.Command(exe, hArgs...)
	hCmd.Env = cleanEnvWithoutMirror()
	hCmd.Stdin = nil
	hCmd.Stdout = nil
	hCmd.Stderr = nil
	hCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := hCmd.Start(); err != nil {
		return nil, fmt.Errorf("启动无头终端会话失败: %w", err)
	}
	targetPID := uint32(hCmd.Process.Pid)

	// Reap the spawned child process asynchronously so exited tabs never become zombies.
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

func openSessionInDesktopTerminal(info SessionInfo) error {
	if info.PID == 0 {
		return fmt.Errorf("无效的会话 PID")
	}
	return fmt.Errorf("%w：请在本机终端执行 iflyterm attach -s %d", errDesktopTerminalUnsupported, info.PID)
}
