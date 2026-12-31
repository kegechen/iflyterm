//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"time"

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

func defaultWinSchtasksQueryOutput(ctx context.Context, taskName string) (string, error) {
	// Use /XML for locale-independent, untruncated Enabled + Exec Command/Arguments inspection.
	cmd := exec.CommandContext(ctx, "schtasks.exe", "/Query", "/TN", taskName, "/XML")
	configureHiddenCmd(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return decodePossibleUTF16Text(out), nil
}

func defaultWinSchtasksEnd(ctx context.Context, taskName string) error {
	cmd := exec.CommandContext(ctx, "schtasks.exe", "/End", "/TN", taskName)
	configureHiddenCmd(cmd)
	return cmd.Run()
}

func defaultWinSchtasksRun(ctx context.Context, taskName string) error {
	cmd := exec.CommandContext(ctx, "schtasks.exe", "/Run", "/TN", taskName)
	configureHiddenCmd(cmd)
	return cmd.Run()
}

func startManagedWebServiceAfterStop(targetExe string) (bool, string) {
	if normalizeWindowsPathForMatch(targetExe) == "" {
		return false, ""
	}
	queryOutFn := winSchtasksQueryOutputFn
	if queryOutFn == nil {
		queryOutFn = defaultWinSchtasksQueryOutput
	}
	endFn := winSchtasksEndFn
	if endFn == nil {
		endFn = defaultWinSchtasksEnd
	}
	runFn := winSchtasksRunFn
	if runFn == nil {
		runFn = defaultWinSchtasksRun
	}
	for _, taskName := range []string{"wt-mirror-web", "iFlyTerm-Web", "TailTerm-Web"} {
		qCtx, qCancel := context.WithTimeout(context.Background(), 5*time.Second)
		taskDef, qErr := queryOutFn(qCtx, taskName)
		qCancel()
		if qErr != nil {
			continue
		}
		// Only run an enabled Scheduled Task whose action actually points to targetExe;
		// prevents multi-version installs from launching a stale/unrelated binary or disabled task.
		if !scheduledTaskMatchesTargetExe(taskDef, targetExe) {
			continue
		}
		// Clear lingering conhost.exe wrapper / Running / delayed-restart state so
		// MultipleInstances=IgnoreNew never silently drops the subsequent `/Run`.
		// Ignore "not currently running" errors from `/End`.
		eCtx, eCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = endFn(eCtx, taskName)
		eCancel()
		if winSchtasksEndWait > 0 {
			time.Sleep(winSchtasksEndWait)
		}
		rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
		rErr := runFn(rCtx, taskName)
		rCancel()
		if rErr == nil {
			return true, fmt.Sprintf("Windows ScheduledTask (%s)", taskName)
		}
	}
	return false, ""
}

func defaultWinSpawnDetachedStart(targetExe string, webArgs []string, flags uint32) error {
	baseEnv := envWithSetVar(os.Environ(), updateReexecGuardEnv, "1")
	logPath := filepath.Join(stateRootDir(), "web.log")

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

func spawnDetachedWebStart(targetExe string, startArgs []string) error {
	webArgs := []string{"web"}
	if len(startArgs) > 1 {
		webArgs = append(webArgs, startArgs[1:]...)
	}
	startFn := winSpawnDetachedStartFn
	if startFn == nil {
		startFn = defaultWinSpawnDetachedStart
	}
	// Strictly require CREATE_BREAKAWAY_FROM_JOB so a web daemon launched from a restricted
	// Job Object (e.g. CI/Agent subprocess) is never silently left attached to the caller's
	// Job Object and killed on exit.
	if err := startFn(targetExe, webArgs, detachedDaemonBaseFlags|windows.CREATE_BREAKAWAY_FROM_JOB); err != nil {
		return fmt.Errorf("当前进程受 Windows Job Object 限制，无法脱离启动独立 web 守护进程 (%w)；已禁止静默降级以防退出连带误杀，请通过计划任务启动（如 Start-ScheduledTask -TaskName 'wt-mirror-web' 或 'iFlyTerm-Web'）", err)
	}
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
