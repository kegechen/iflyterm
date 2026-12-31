//go:build darwin || linux

package main

import (
	"os/exec"
	"syscall"
)

func configureHiddenCmd(cmd *exec.Cmd) {
	_ = cmd
}

func configureDetachedDaemonCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}

func startDetachedDaemonProcess(build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := build()
	configureDetachedDaemonCmd(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}
