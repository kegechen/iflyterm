//go:build windows

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modVersionDLL               = windows.NewLazySystemDLL("version.dll")
	procGetFileVersionInfoSizeW = modVersionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfoW     = modVersionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValueW          = modVersionDLL.NewProc("VerQueryValueW")
)

func readWindowsExeFileVersion(exePath string) string {
	pathPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return ""
	}
	var handle uint32
	size, _, _ := procGetFileVersionInfoSizeW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if size == 0 || size > 4*1024*1024 {
		return ""
	}
	buf := make([]byte, size)
	r1, _, _ := procGetFileVersionInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(handle),
		size,
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if r1 == 0 {
		return ""
	}
	rootPtr, err := windows.UTF16PtrFromString(`\`)
	if err != nil {
		return ""
	}
	var infoPtr uintptr
	var infoLen uint32
	basePtr := uintptr(unsafe.Pointer(&buf[0]))
	r2, _, _ := procVerQueryValueW.Call(
		basePtr,
		uintptr(unsafe.Pointer(rootPtr)),
		uintptr(unsafe.Pointer(&infoPtr)),
		uintptr(unsafe.Pointer(&infoLen)),
	)
	runtime.KeepAlive(rootPtr)
	if r2 == 0 || infoPtr < basePtr || infoLen < 16 {
		return ""
	}
	off := infoPtr - basePtr
	if off > uintptr(len(buf)) || uintptr(len(buf))-off < 16 {
		return ""
	}
	// VS_FIXEDFILEINFO ABI: [0..4] dwSignature (0xFEEF04BD), [8..12] dwFileVersionMS, [12..16] dwFileVersionLS.
	sig := binary.LittleEndian.Uint32(buf[off : off+4])
	if sig != 0xFEEF04BD {
		return ""
	}
	fileVerMS := binary.LittleEndian.Uint32(buf[off+8 : off+12])
	fileVerLS := binary.LittleEndian.Uint32(buf[off+12 : off+16])
	runtime.KeepAlive(buf)
	maj := (fileVerMS >> 16) & 0xffff
	min := fileVerMS & 0xffff
	pat := (fileVerLS >> 16) & 0xffff
	bld := fileVerLS & 0xffff
	if maj == 0 && min == 0 && pat == 0 && bld == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d", maj, min, pat)
}

func detectLocalAStudioEnv() astudioLocalEnv {
	running := isLocalAStudioProcessRunningWindows()
	exePath, ver := findLocalAStudioWindows()
	installed := exePath != "" || running
	return astudioLocalEnv{
		Installed:        installed,
		Running:          running,
		ExePath:          exePath,
		Version:          ver,
		VersionSupported: computeLocalVersionSupported(installed, ver),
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

func findLocalAStudioWindows() (bestExe string, bestVer string) {
	consider := func(cand, regVer string) {
		if !isSafeLocalWindowsExePath(cand) || !isExistingRegularFile(cand) {
			return
		}
		// Prefer the PE FileVersion on disk (accurate even after in-place auto-updates),
		// falling back to the Uninstall registry DisplayVersion/DisplayName.
		ver := normalizeAStudioVersionString(readWindowsExeFileVersion(cand))
		if ver == "" {
			ver = normalizeAStudioVersionString(regVer)
		}
		if bestExe == "" || compareAStudioSemver(ver, bestVer) > 0 {
			bestExe = cand
			bestVer = ver
		}
	}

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
			displayVer, _, _ := sk.GetStringValue("DisplayVersion")
			installLoc, _, _ := sk.GetStringValue("InstallLocation")
			displayIcon, _, _ := sk.GetStringValue("DisplayIcon")
			uninstallStr, _, _ := sk.GetStringValue("UninstallString")
			_ = sk.Close()

			regVer := strings.TrimSpace(displayVer)
			if regVer == "" {
				regVer = displayName
			}
			if loc := strings.TrimSpace(strings.Trim(installLoc, `"`)); loc != "" {
				consider(filepath.Join(loc, "AStudio.exe"), regVer)
			}
			if iconExe := extractWindowsExeFromRegValue(displayIcon); iconExe != "" {
				consider(iconExe, regVer)
				consider(filepath.Join(filepath.Dir(iconExe), "AStudio.exe"), regVer)
			}
			if uninstExe := extractWindowsExeFromRegValue(uninstallStr); uninstExe != "" {
				consider(filepath.Join(filepath.Dir(uninstExe), "AStudio.exe"), regVer)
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
		consider(cand, "")
	}
	if p, err := exec.LookPath("AStudio.exe"); err == nil {
		consider(p, "")
	}
	return bestExe, bestVer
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
