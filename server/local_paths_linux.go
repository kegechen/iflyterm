//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

func pickLocalPathsNative(ctx context.Context, mode, initialDir string) ([]string, bool, error) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		return nil, false, errLocalPickerUnsupported
	}

	if zenityPath, err := exec.LookPath("zenity"); err == nil {
		args := []string{"--file-selection", "--multiple", "--separator=\n"}
		if mode == "folder" {
			args = append(args, "--directory", "--title=选择本机目录（直引路径）")
		} else {
			args = append(args, "--title=选择本机文件（直引路径）")
		}
		if initialDir != "" {
			args = append(args, "--filename="+strings.TrimRight(initialDir, "/")+"/")
		}
		cmd := exec.CommandContext(ctx, zenityPath, args...)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return nil, true, nil
			}
			return nil, false, err
		}
		return splitLinuxLines(stdout.String()), false, nil
	}

	if kdialogPath, err := exec.LookPath("kdialog"); err == nil {
		var args []string
		startDir := initialDir
		if startDir == "" {
			startDir = "."
		}
		if mode == "folder" {
			args = []string{"--title", "选择本机目录（直引路径）", "--getexistingdirectory", startDir}
		} else {
			args = []string{"--title", "选择本机文件（直引路径）", "--multiple", "--separate-output", "--getopenfilename", startDir}
		}
		cmd := exec.CommandContext(ctx, kdialogPath, args...)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return nil, true, nil
			}
			return nil, false, err
		}
		return splitLinuxLines(stdout.String()), false, nil
	}

	return nil, false, errLocalPickerUnsupported
}

func readClipboardPathsNative(ctx context.Context) ([]string, error) {
	tctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		if wlPaste, err := exec.LookPath("wl-paste"); err == nil {
			cmd := exec.CommandContext(tctx, wlPaste, "--no-newline", "--type", "text/uri-list")
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Run(); err == nil {
				if paths := parseFileURIList(stdout.String()); len(paths) > 0 {
					return paths, nil
				}
			}
		}
	}
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		if xclip, err := exec.LookPath("xclip"); err == nil {
			cmd := exec.CommandContext(tctx, xclip, "-selection", "clipboard", "-o", "-t", "text/uri-list")
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Run(); err == nil {
				if paths := parseFileURIList(stdout.String()); len(paths) > 0 {
					return paths, nil
				}
			}
		}
	}
	return nil, nil
}

func splitLinuxLines(raw string) []string {
	var out []string
	for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t != "" {
			out = append(out, t)
			if len(out) >= localPathsMaxCount {
				break
			}
		}
	}
	return out
}
