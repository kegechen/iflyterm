//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"golang.org/x/sys/windows"
)

var (
	procGetConsoleWindow = modKernel32.NewProc("GetConsoleWindow")
)

func hasConsoleWindow() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	return hwnd != 0
}

func tryAcquireOSFileLock(lockPath string) (func(), bool) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false
	}
	var ol windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, false
	}
	return func() {
		var uol windows.Overlapped
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &uol)
		_ = f.Close()
	}, true
}

func configureSmokeTestCmd(cmd *exec.Cmd) {
	configureHiddenCmd(cmd)
}

func verifySecureUpdatesDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("更新目录异常（非普通目录）: %s", dir)
	}
	return nil
}

func reexecUpdatedBinary(targetExe string, args []string) (int, bool) {
	return reexecBinaryWithGuard(targetExe, args, updateReexecGuardEnv)
}

func reexecBinaryWithGuard(targetExe string, args []string, guardEnvKey string) (int, bool) {
	code, _, ok := reexecSupervisedChild(targetExe, args, guardEnvKey, nil)
	return code, ok
}

// reexecSupervisedChild spawns targetExe with stdio attached, notifies onStart(childPID)
// immediately after Start() succeeds so trial tracking covers even pre-main crashes,
// and waits for completion while ignoring Ctrl+C in the wrapper parent.
func reexecSupervisedChild(targetExe string, args []string, guardEnvKey string, onStart func(pid uint32)) (exitCode int, childPID uint32, started bool) {
	var subArgs []string
	if len(args) > 1 {
		subArgs = args[1:]
	}
	cmd := exec.Command(targetExe, subArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = envWithSetVar(os.Environ(), guardEnvKey, "1")
	// Prevent spawning a visible CMD window when re-execing from a windowless
	// background process, while preserving console attachment for foreground CLI/web runs.
	if !hasConsoleWindow() {
		configureHiddenCmd(cmd)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[update] 切换进程失败: %v\n", err)
		return 1, 0, false
	}
	if cmd.Process != nil {
		childPID = uint32(cmd.Process.Pid)
		if onStart != nil {
			onStart(childPID)
		}
	}
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), childPID, true
		}
		return 1, childPID, true
	}
	return 0, childPID, true
}

func execRawShellPassthroughPlatform(cmdArgs []string, cwd string) int {
	c := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	if cwd != "" {
		c.Dir = cwd
	}
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr

	// Ignore Ctrl+C in the passthrough parent so interrupting a child command does not kill the tab.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "[iFlyTerm] 降级启动原始终端失败: %v\n", err)
		return 1
	}
	return 0
}

func restartRunningManagedWebServiceDirect(oldPID uint32, targetExe string) (bool, string) {
	// Windows ScheduledTasks registered with MultipleInstances=IgnoreNew require the old process
	// to exit first before `schtasks /Run` will spawn the replacement.
	_ = oldPID
	_ = targetExe
	return false, ""
}

func startManagedWebServiceAfterStop(targetExe string) (bool, string) {
	// On Windows, scheduled tasks (iFlyTerm-Web / TailTerm-Web / wt-mirror-web) are AtLogOn
	// bootstrap triggers that run `iflyterm web-daemon start ...` and exit immediately rather
	// than supervising the daemon. Invoking `schtasks /Run` on existing InteractiveToken tasks
	// flashes a visible CMD console window for CUI binaries, so self-upgrade restarts the daemon
	// directly via spawnDetachedWebStart (windowless, job-breakaway, preserving live web.json args).
	_ = targetExe
	return false, ""
}

func spawnDetachedWebStart(targetExe string, startArgs []string) error {
	webArgs := []string{"web"}
	if len(startArgs) > 1 {
		webArgs = append(webArgs, startArgs[1:]...)
	}
	baseEnv := envWithSetVar(os.Environ(), updateReexecGuardEnv, "1")
	logPath := filepath.Join(stateRootDir(), "web.log")

	tryStart := func(flags uint32) error {
		cmd := exec.Command(targetExe, webArgs...)
		cmd.Env = baseEnv
		configureDetachedDaemonCmdWithFlags(cmd, flags)
		logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			cmd.Stdout = logFile
			cmd.Stderr = logFile
		}
		err = cmd.Start()
		if logFile != nil {
			_ = logFile.Close()
		}
		if err != nil {
			return err
		}
		if cmd.Process != nil {
			_ = cmd.Process.Release()
		}
		return nil
	}

	if err := tryStart(detachedDaemonBaseFlags | windows.CREATE_BREAKAWAY_FROM_JOB); err == nil {
		return nil
	}
	if err := tryStart(detachedDaemonBaseFlags); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "[update] 提示：当前进程受 Job Object 限制，已降级以无脱离模式重启 web 守护进程。")
	return nil
}

func spawnDetachedUpgrade(targetExe string) (uint32, error) {
	baseEnv := envWithSetVar(os.Environ(), updateReexecGuardEnv, "1")
	baseEnv = envWithSetVar(baseEnv, remoteUpgradeTriggerEnv, "1")

	logPath := filepath.Join(stateRootDir(), "upgrade.log")
	tryStart := func(flags uint32) (uint32, error) {
		cmd := exec.Command(targetExe, "upgrade")
		cmd.Env = baseEnv
		configureDetachedDaemonCmdWithFlags(cmd, flags)
		logFile, lerr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if lerr == nil {
			cmd.Stdout = logFile
			cmd.Stderr = logFile
		}
		err := cmd.Start()
		if logFile != nil {
			_ = logFile.Close()
		}
		if err != nil {
			return 0, err
		}
		var pid uint32
		if cmd.Process != nil {
			pid = uint32(cmd.Process.Pid)
			_ = cmd.Process.Release()
		}
		return pid, nil
	}

	if pid, err := tryStart(detachedDaemonBaseFlags | windows.CREATE_BREAKAWAY_FROM_JOB); err == nil {
		return pid, nil
	}
	return tryStart(detachedDaemonBaseFlags)
}
