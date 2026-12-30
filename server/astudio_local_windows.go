//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func detectLocalAStudioEnv() astudioLocalEnv {
	running := isLocalAStudioProcessRunningWindows()
	exePath := findLocalAStudioExeWindows()
	return astudioLocalEnv{
		Installed: exePath != "" || running,
		Running:   running,
		ExePath:   exePath,
	}
}

func isLocalAStudioProcessRunningWindows() bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return false
	}
	for {
		exe := windows.UTF16ToString(pe.ExeFile[:])
		if strings.EqualFold(exe, "AStudio.exe") {
			return true
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return false
}

func isExistingRegularFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func findLocalAStudioExeWindows() string {
	// 1. Check standard Windows Uninstall registry hives (handles custom install drives such as D:\Program Files\AStudio).
	type regRoot struct {
		root registry.Key
		path string
	}
	roots := []regRoot{
		{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
	}
	for _, r := range roots {
		k, err := registry.OpenKey(r.root, r.path, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		subNames, err := k.ReadSubKeyNames(-1)
		_ = k.Close()
		if err != nil {
			continue
		}
		for _, sub := range subNames {
			sk, err := registry.OpenKey(r.root, r.path+`\`+sub, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			displayName, _, _ := sk.GetStringValue("DisplayName")
			if !isAStudioDisplayName(displayName) {
				_ = sk.Close()
				continue
			}
			installLoc, _, _ := sk.GetStringValue("InstallLocation")
			displayIcon, _, _ := sk.GetStringValue("DisplayIcon")
			uninstallStr, _, _ := sk.GetStringValue("UninstallString")
			_ = sk.Close()

			if loc := strings.TrimSpace(strings.Trim(installLoc, `"`)); loc != "" {
				cand := filepath.Join(loc, "AStudio.exe")
				if isSafeLocalWindowsExePath(cand) && isExistingRegularFile(cand) {
					return cand
				}
			}
			if iconExe := extractWindowsExeFromRegValue(displayIcon); iconExe != "" {
				if isSafeLocalWindowsExePath(iconExe) && isExistingRegularFile(iconExe) {
					return iconExe
				}
				cand := filepath.Join(filepath.Dir(iconExe), "AStudio.exe")
				if isSafeLocalWindowsExePath(cand) && isExistingRegularFile(cand) {
					return cand
				}
			}
			if uninstExe := extractWindowsExeFromRegValue(uninstallStr); uninstExe != "" {
				cand := filepath.Join(filepath.Dir(uninstExe), "AStudio.exe")
				if isSafeLocalWindowsExePath(cand) && isExistingRegularFile(cand) {
					return cand
				}
			}
		}
	}

	// 2. Fallback to standard installation paths.
	var candidates []string
	if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
		candidates = append(candidates,
			filepath.Join(localApp, "Programs", "AStudio", "AStudio.exe"),
			filepath.Join(localApp, "AStudio", "AStudio.exe"),
		)
	}
	if pf := strings.TrimSpace(os.Getenv("ProgramFiles")); pf != "" {
		candidates = append(candidates, filepath.Join(pf, "AStudio", "AStudio.exe"))
	}
	if pf86 := strings.TrimSpace(os.Getenv("ProgramFiles(x86)")); pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "AStudio", "AStudio.exe"))
	}
	for _, cand := range candidates {
		if isSafeLocalWindowsExePath(cand) && isExistingRegularFile(cand) {
			return cand
		}
	}
	if p, err := exec.LookPath("AStudio.exe"); err == nil && isSafeLocalWindowsExePath(p) && isExistingRegularFile(p) {
		return p
	}
	return ""
}

func launchLocalAStudioApp(exePath string) error {
	exePath = strings.TrimSpace(exePath)
	if !isSafeLocalWindowsExePath(exePath) || !isExistingRegularFile(exePath) {
		return errors.New("未找到有效的本机 AStudio 可执行程序")
	}
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		return errors.New("启动本机 AStudio 失败")
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}
