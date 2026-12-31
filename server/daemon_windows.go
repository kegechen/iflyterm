//go:build windows

package main

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// detachedDaemonBaseFlags launches a detached long-lived Windows background
// process with a hidden console (CREATE_NO_WINDOW) and its own process group.
// Avoid combining CREATE_NO_WINDOW with DETACHED_PROCESS because MSDN documents
// those flags as mutually exclusive, and keeping a hidden console prevents child
// CLI commands from spawning visible console windows.
const detachedDaemonBaseFlags = uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)

func configureHiddenCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
}

func configureDetachedDaemonCmd(cmd *exec.Cmd) {
	configureDetachedDaemonCmdWithFlags(cmd, detachedDaemonBaseFlags)
}

func configureDetachedDaemonCmdWithFlags(cmd *exec.Cmd, flags uint32) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: flags,
	}
}

func startDetachedHiddenCmd(build func(flags uint32) *exec.Cmd) (*exec.Cmd, error) {
	cmd := build(detachedDaemonBaseFlags | windows.CREATE_BREAKAWAY_FROM_JOB)
	if err := cmd.Start(); err == nil {
		return cmd, nil
	}
	cmd = build(detachedDaemonBaseFlags)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func startDetachedDaemonProcess(build func() *exec.Cmd) (*exec.Cmd, error) {
	return startDetachedHiddenCmd(func(flags uint32) *exec.Cmd {
		c := build()
		configureDetachedDaemonCmdWithFlags(c, flags)
		return c
	})
}
