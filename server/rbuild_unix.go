//go:build darwin || linux

package main

import (
	"context"
	"os"
	"os/exec"
	"time"
)

func runExternalBuildCmd(ctx context.Context, exePath string, args ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if fi, err := os.Stat(exePath); err == nil && fi.Mode()&0111 != 0 {
		cmd = exec.CommandContext(ctx, exePath, args...)
	} else {
		fullArgs := append([]string{exePath}, args...)
		cmd = exec.CommandContext(ctx, "/bin/sh", fullArgs...)
	}
	cmd.WaitDelay = 500 * time.Millisecond
	return cmd.CombinedOutput()
}

func runBuildStatusScript(ctx context.Context, scriptPath string) ([]byte, error) {
	return runExternalBuildCmd(ctx, scriptPath, "status")
}
