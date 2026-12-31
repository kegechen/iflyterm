//go:build windows

package main

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func runExternalBuildCmd(ctx context.Context, exePath string, args ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if strings.HasSuffix(strings.ToLower(exePath), ".ps1") {
		psExe := "pwsh.exe"
		if _, err := exec.LookPath(psExe); err != nil {
			psExe = "powershell.exe"
		}
		fullArgs := append([]string{"-NoProfile", "-NonInteractive", "-File", exePath}, args...)
		cmd = exec.CommandContext(ctx, psExe, fullArgs...)
	} else {
		cmd = exec.CommandContext(ctx, exePath, args...)
	}
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = 500 * time.Millisecond
	return cmd.CombinedOutput()
}

func runBuildStatusScript(ctx context.Context, scriptPath string) ([]byte, error) {
	return runExternalBuildCmd(ctx, scriptPath, "status")
}
