//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var macOSPlistShortVerRe = regexp.MustCompile(`<key>\s*CFBundleShortVersionString\s*</key>\s*<string>\s*([^<\s]+)\s*</string>`)

func readMacOSAppVersion(appPath string) string {
	raw, err := os.ReadFile(filepath.Join(appPath, "Contents", "Info.plist"))
	if err != nil {
		return ""
	}
	m := macOSPlistShortVerRe.FindSubmatch(raw)
	if len(m) != 2 {
		return ""
	}
	return normalizeAStudioVersionString(string(m[1]))
}

func detectLocalAStudioEnv() astudioLocalEnv {
	running := isLocalAStudioProcessRunningUnix()
	exePath := findLocalAStudioAppUnix()
	ver := ""
	if runtime.GOOS == "darwin" && exePath != "" {
		ver = readMacOSAppVersion(exePath)
	}
	installed := exePath != "" || running
	return astudioLocalEnv{
		Installed:        installed,
		Running:          running,
		ExePath:          exePath,
		Version:          ver,
		VersionSupported: computeLocalVersionSupported(installed, ver),
	}
}

func isLocalAStudioProcessRunningUnix() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	args := []string{"-xi", "astudio"}
	if runtime.GOOS == "darwin" {
		args = []string{"-x", "AStudio"}
	}
	cmd := exec.CommandContext(ctx, "pgrep", args...)
	return cmd.Run() == nil
}

func findLocalAStudioAppUnix() string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		candidates := []string{"/Applications/AStudio.app"}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, "Applications", "AStudio.app"))
		}
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && info.IsDir() {
				return c
			}
		}
		return ""
	}
	for _, bin := range []string{"astudio", "AStudio"} {
		if p, err := exec.LookPath(bin); err == nil && p != "" {
			return p
		}
	}
	for _, c := range []string{"/opt/AStudio/astudio", "/usr/bin/astudio", "/usr/local/bin/astudio"} {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func launchLocalAStudioApp(appPath string) error {
	appPath = filepath.Clean(strings.TrimSpace(appPath))
	if appPath == "" || !filepath.IsAbs(appPath) || strings.HasPrefix(appPath, "-") {
		return errors.New("未找到有效的本机 AStudio 程序")
	}
	info, err := os.Stat(appPath)
	if err != nil {
		return errors.New("未找到有效的本机 AStudio 程序")
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		if !info.IsDir() || !strings.HasSuffix(strings.ToLower(appPath), ".app") {
			return errors.New("未找到有效的本机 AStudio 程序")
		}
		cmd = exec.Command("open", "-a", appPath)
	} else {
		if info.IsDir() {
			return errors.New("未找到有效的本机 AStudio 程序")
		}
		cmd = exec.Command(appPath)
		cmd.Dir = filepath.Dir(appPath)
	}
	if err := cmd.Start(); err != nil {
		return errors.New("启动本机 AStudio 失败")
	}
	// Reap the spawned child process asynchronously so Unix never leaks <defunct> zombies.
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
