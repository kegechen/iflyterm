//go:build windows

package main

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ntdllDLL                   = windows.NewLazySystemDLL("ntdll.dll")
	procNtQueryInformationProc = ntdllDLL.NewProc("NtQueryInformationProcess")
)

const processCommandLineInformation = 60

// queryProcessCommandLineNative reads a process's command line via ntdll!NtQueryInformationProcess
// in <0.5ms with zero child processes.
func queryProcessCommandLineNative(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	bufSize := uint32(4096)
	for attempt := 0; attempt < 2; attempt++ {
		buf := make([]byte, bufSize)
		var retLen uint32
		r0, _, _ := procNtQueryInformationProc.Call(
			uintptr(h),
			uintptr(processCommandLineInformation),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&retLen)),
		)
		if r0 == 0 {
			if len(buf) < int(unsafe.Sizeof(windows.NTUnicodeString{})) {
				return ""
			}
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			if us.Buffer == nil || us.Length == 0 {
				return ""
			}
			return us.String()
		}
		// STATUS_INFO_LENGTH_MISMATCH (0xC0000004) or STATUS_BUFFER_TOO_SMALL (0xC0000023)
		if (r0 == 0xC0000004 || r0 == 0xC0000023) && retLen > bufSize && retLen <= 256*1024 {
			bufSize = retLen
			continue
		}
		return ""
	}
	return ""
}

// parseWindowsCommandLineArgv parses a raw Windows command line losslessly via shell32 CommandLineToArgvW.
func parseWindowsCommandLineArgv(cmdLine string) ([]string, bool) {
	s := strings.TrimSpace(cmdLine)
	if s == "" {
		return nil, true
	}
	ptr, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return splitCmdLineTokens(s), true
	}
	var argc int32
	argv, err := windows.CommandLineToArgv(ptr, &argc)
	if err != nil || argv == nil || argc <= 0 {
		return splitCmdLineTokens(s), true
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argv)))
	n := int(argc)
	if n > len(argv) {
		n = len(argv)
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		if argv[i] == nil {
			continue
		}
		out = append(out, windows.UTF16PtrToString(&argv[i][0]))
	}
	return out, true
}

func queryProcessCommandArgsNative(pid uint32) ([]string, bool) {
	cl := queryProcessCommandLineNative(pid)
	if strings.TrimSpace(cl) == "" {
		return nil, true
	}
	return parseWindowsCommandLineArgv(cl)
}

func queryProcessNameNative(pid uint32) string {
	args, _ := queryProcessCommandArgsNative(pid)
	if len(args) > 0 {
		return strings.ToLower(baseNameAnyOS(args[0]))
	}
	return ""
}

func snapshotProcesses() map[uint32]procEntry {
	out := make(map[uint32]procEntry)
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return out
	}
	for {
		out[pe.ProcessID] = procEntry{
			PID:  pe.ProcessID,
			PPID: pe.ParentProcessID,
			Name: strings.ToLower(windows.UTF16ToString(pe.ExeFile[:])),
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return out
}

func queryProcessCwd(pid uint32) string {
	// Windows relies on OSC 9;9 dynamic CWD tracking.
	return ""
}

func queryProcessStartTime(pid uint32) time.Time {
	if pid == 0 {
		return time.Time{}
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func isProcessAlive(pid uint32) bool {
	if pid == 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func terminateSessionProcess(pid uint32) error {
	if pid == 0 {
		return fmt.Errorf("invalid pid 0")
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 0)
}
