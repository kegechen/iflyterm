//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func defaultShellCmd() []string {
	if p, err := exec.LookPath("pwsh.exe"); err == nil {
		return []string{p}
	}
	candidates := []string{
		`C:\Program Files\PowerShell\7\pwsh.exe`,
		`D:\Program Files\PowerShell\7\pwsh.exe`,
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return []string{c}
		}
	}
	return []string{"powershell.exe"}
}

func startTerminalPTY(argv []string, cwd string, cols, rows uint16) (terminalPTY, error) {
	if len(argv) == 0 {
		argv = defaultShellCmd()
	}
	cmdline := windows.ComposeCommandLine(argv)
	return startConPTY(cmdline, cwd, cols, rows)
}

const (
	enableWindowInput               = 0x0008
	enableMouseInput                = 0x0010
	enableInsertMode                = 0x0020
	enableQuickEditMode             = 0x0040
	enableExtendedFlags             = 0x0080
	enableAutoPosition              = 0x0100
	enableVirtualTerminalInput      = 0x0200
	enableVirtualTerminalProcessing = 0x0004
	disableNewlineAutoReturn        = 0x0008
	consolePrivateInputModes        = enableInsertMode | enableQuickEditMode | enableExtendedFlags | enableAutoPosition
)

var (
	modKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procSetConsoleCP     = modKernel32.NewProc("SetConsoleCP")
	procSetConsoleOutCP  = modKernel32.NewProc("SetConsoleOutputCP")
	procGetConsoleCP     = modKernel32.NewProc("GetConsoleCP")
	procGetConsoleOutCP  = modKernel32.NewProc("GetConsoleOutputCP")
	procSetCtrlHandler   = modKernel32.NewProc("SetConsoleCtrlHandler")
)

type conPTY struct {
	hpc     windows.Handle
	inW     windows.Handle
	outR    windows.Handle
	process windows.Handle
	job     windows.Handle
	pid     uint32

	mu        sync.Mutex
	cols      uint16
	rows      uint16
	closed    bool
	closeOnce sync.Once
}

func startConPTY(cmdline string, cwd string, cols, rows uint16) (*conPTY, error) {
	if cols < 20 {
		cols = 80
	}
	if rows < 5 {
		rows = 24
	}
	// Restore default Ctrl+C inheritance for child processes.
	procSetCtrlHandler.Call(0, 0)

	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("create input pipe: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, fmt.Errorf("create output pipe: %w", err)
	}

	var hpc windows.Handle
	sz := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.CreatePseudoConsole(sz, inR, outW, 0, &hpc); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		windows.CloseHandle(outW)
		return nil, fmt.Errorf("CreatePseudoConsole: %w", err)
	}
	// ConPTY holds its own references to inR/outW.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)

	fail := func(err error) (*conPTY, error) {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(fmt.Errorf("NewProcThreadAttributeList: %w", err))
	}
	defer attrs.Delete()

	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&hpc)), unsafe.Sizeof(hpc)); err != nil {
		return fail(fmt.Errorf("UpdateProcThreadAttribute: %w", err))
	}

	cmdlineW, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return fail(fmt.Errorf("cmdline utf16: %w", err))
	}
	var cwdW *uint16
	if cwd != "" {
		cwdW, err = windows.UTF16PtrFromString(cwd)
		if err != nil {
			return fail(fmt.Errorf("cwd utf16: %w", err))
		}
	}

	// Mark environment so child processes can detect mirror wrapper and invoke askpass when mobile is active.
	envOverrides := map[string]string{
		"WT_MIRROR_ACTIVE": "1",
	}
	for k, v := range askpassEnvOverrides() {
		envOverrides[k] = v
	}
	env := setEnvDedup(os.Environ(), envOverrides, true)
	envBlock := make([]uint16, 0, 4096)
	for _, kv := range env {
		u, uerr := windows.UTF16FromString(kv)
		if uerr != nil {
			continue
		}
		envBlock = append(envBlock, u...)
	}
	envBlock = append(envBlock, 0)

	var si windows.StartupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	si.ProcThreadAttributeList = attrs.List()

	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(nil, cmdlineW, nil, nil, false, flags, &envBlock[0], cwdW, &si.StartupInfo, &pi); err != nil {
		return fail(fmt.Errorf("CreateProcess(%s): %w", cmdline, err))
	}

	job, jerr := createConPTYJobObject()
	if jerr == nil {
		if aerr := windows.AssignProcessToJobObject(job, pi.Process); aerr != nil {
			_ = windows.CloseHandle(job)
			job = 0
		}
	}

	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		if job != 0 {
			windows.CloseHandle(job)
		}
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Process)
		windows.CloseHandle(pi.Thread)
		return fail(fmt.Errorf("ResumeThread: %w", err))
	}
	windows.CloseHandle(pi.Thread)

	return &conPTY{
		hpc:     hpc,
		inW:     inW,
		outR:    outR,
		process: pi.Process,
		job:     job,
		pid:     pi.ProcessId,
		cols:    cols,
		rows:    rows,
	}, nil
}

// conPTYJobLimitFlags terminates ordinary terminal descendants (pwsh, agy, node, etc.) when the
// terminal closes while still allowing detached background daemons and headless sessions launched
// with CREATE_BREAKAWAY_FROM_JOB (startDetachedHiddenCmd) to escape the tab's Job Object so closing
// one terminal tab can never cascade-kill unrelated background sessions.
const conPTYJobLimitFlags = uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK)

func createConPTYJobObject() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = conPTYJobLimitFlags
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)),
		uint32(unsafe.Sizeof(limit)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func (p *conPTY) Read(buf []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(p.outR, buf, &n, nil)
	if err != nil {
		if err == windows.ERROR_BROKEN_PIPE || err == windows.ERROR_HANDLE_EOF {
			return int(n), io.EOF
		}
		return int(n), err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (p *conPTY) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	total := 0
	for total < len(data) {
		var n uint32
		if err := windows.WriteFile(p.inW, data[total:], &n, nil); err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		total += int(n)
	}
	return total, nil
}

func (p *conPTY) Resize(cols, rows uint16) error {
	if cols < 20 {
		cols = 20
	}
	if rows < 5 {
		rows = 5
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if p.cols == cols && p.rows == rows {
		return nil
	}
	if err := windows.ResizePseudoConsole(p.hpc, windows.Coord{X: int16(cols), Y: int16(rows)}); err != nil {
		return err
	}
	p.cols = cols
	p.rows = rows
	return nil
}

func (p *conPTY) Size() (uint16, uint16) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cols, p.rows
}

func (p *conPTY) ChildPID() uint32 {
	return p.pid
}

func (p *conPTY) WaitExit() int {
	return p.Wait()
}

func (p *conPTY) EchoState() string {
	// Windows ConPTY does not expose inner console ECHO mode to the host process.
	return "unknown"
}

func (p *conPTY) Wait() int {
	_, _ = windows.WaitForSingleObject(p.process, windows.INFINITE)
	var code uint32
	_ = windows.GetExitCodeProcess(p.process, &code)
	return int(code)
}

func (p *conPTY) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()

		windows.ClosePseudoConsole(p.hpc)
		windows.CloseHandle(p.inW)
		windows.CloseHandle(p.outR)
		if p.job != 0 {
			windows.CloseHandle(p.job)
		}
		windows.CloseHandle(p.process)
	})
	return nil
}

// mouseModePolicy controls when rawConsoleController enables outer ENABLE_MOUSE_INPUT
// (clearing QuickEdit so OpenConsole emits WriteSGR1006 to Windows Terminal).
//
// Windows inbox ConPTY (conhost.exe) consumes DECSET 1000/1002/1003/1006 internally
// and never forwards mouse-enable sequences to its output pipe; it DOES reliably forward
// alternate screen transitions (?1049h/?1049l). Therefore the default "auto" policy
// enables outer mouse mode when entering alternate screen AND the session process tree
// contains a known mouse-aware TUI (or if explicit mouse DECSET is forwarded).
type mouseModePolicy int

const (
	mousePolicyAuto mouseModePolicy = iota // default: alt-screen + mouse-capable TUI allowlist (or explicit mouse DECSET)
	mousePolicyAlt                         // any alt-screen app (or explicit mouse DECSET)
	mousePolicyAlways                      // always keep outer mouse input enabled while mirrored
	mousePolicyOff                         // never enable outer mouse input (preserve legacy QuickEdit)
)

const defaultAltMouseProbeInterval = 500 * time.Millisecond

func parseMouseModePolicy(raw string) mouseModePolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "allowlist":
		return mousePolicyAuto
	case "alt", "altscreen", "alt-screen":
		return mousePolicyAlt
	case "always", "on", "1", "true":
		return mousePolicyAlways
	case "off", "0", "false", "none":
		return mousePolicyOff
	default:
		return mousePolicyAuto
	}
}

func resolveMouseModePolicy() mouseModePolicy {
	if v, ok := os.LookupEnv("WT_MIRROR_MOUSE"); ok && strings.TrimSpace(v) != "" {
		return parseMouseModePolicy(v)
	}
	if v, ok := os.LookupEnv("IFLYTERM_MOUSE"); ok && strings.TrimSpace(v) != "" {
		return parseMouseModePolicy(v)
	}
	return mousePolicyAuto
}

// isMouseCapableTUIImage reports whether a Windows process image name belongs to
// a known full-screen TUI runtime that handles SGR mouse sequences when in alt-screen.
// Non-mouse alt-screen apps (less, man, unconfigured vim) are intentionally excluded
// in default "auto" mode so SGR mouse sequences do not leak into their input.
func isMouseCapableTUIImage(exe string) bool {
	name := strings.ToLower(strings.TrimSpace(exe))
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimSuffix(name, ".exe")
	switch name {
	case "pi", "node", "bun", "deno", "claude", "codex", "agy", "antigravity", "gemini", "opencode":
		return true
	default:
		return false
	}
}

// hasMouseCapableTUIInTree checks rootPID and all of its active descendants for
// any process matching isMouseCapableTUIImage.
func hasMouseCapableTUIInTree(rootPID uint32) bool {
	if rootPID == 0 {
		return false
	}
	res := detectMouseCapablePIDs([]uint32{rootPID})
	return res[rootPID]
}

// detectMouseCapablePIDs checks each rootPID (and all active descendants) against
// isMouseCapableTUIImage using a single Toolhelp process snapshot.
func detectMouseCapablePIDs(rootPIDs []uint32) map[uint32]bool {
	if len(rootPIDs) == 0 {
		return nil
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)

	children := make(map[uint32][]uint32)
	names := make(map[uint32]string)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err := windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		pid := entry.ProcessID
		names[pid] = windows.UTF16ToString(entry.ExeFile[:])
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], pid)
	}

	out := make(map[uint32]bool, len(rootPIDs))
	for _, rootPID := range rootPIDs {
		if rootPID == 0 {
			continue
		}
		if _, done := out[rootPID]; done {
			continue
		}
		visited := map[uint32]bool{rootPID: true}
		queue := []uint32{rootPID}
		found := false
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if name, ok := names[cur]; ok && isMouseCapableTUIImage(name) {
				found = true
				break
			}
			for _, child := range children[cur] {
				if !visited[child] {
					visited[child] = true
					queue = append(queue, child)
				}
			}
		}
		out[rootPID] = found
	}
	return out
}

// rawConsoleController manages the outer Windows console mode during a mirrored session.
// By default it preserves Windows Terminal's native QuickEdit mouse selection and scrollback,
// and dynamically enables ENABLE_MOUSE_INPUT|ENABLE_WINDOW_INPUT (temporarily suspending
// QuickEdit so OpenConsole emits WriteSGR1006) only when an inner mouse-capable TUI enters
// alternate screen (or explicit mouse DECSET is forwarded).
type rawConsoleController struct {
	isConsole         bool
	mu                sync.Mutex
	inH               windows.Handle
	outH              windows.Handle
	origIn            uint32
	origOut           uint32
	origInCP          uintptr
	origOutCP         uintptr
	policy            mouseModePolicy
	rootPID           uint32
	mouseOn           bool
	restored          bool
	altAllowCached     bool
	altAllowCheckedAt  time.Time
	altProbeInterval   time.Duration
	altProbeBackoffMax time.Duration
	altFalseStreak     int
	altProbeGen        uint64
	altAllowAsync     atomic.Bool
	altAllowHasSample atomic.Bool
	altProbeOnce      sync.Once
	altProbeWakeCh    chan struct{}
	altProbeStopCh    chan struct{}
	altProbeStopOnce  sync.Once
	forceAsyncProbe   bool
	tracker           vtMouseModeTracker
	setModeFn         func(uint32)
	writeOutFn        func([]byte)
	allowAltMouseFn   func() bool
	nowFn             func() time.Time
}

func computeConsoleInputMode(origIn uint32, mouseEnabled bool) uint32 {
	// Disable line buffering, echo, and Ctrl+C signal translation; enable VT input.
	// Explicitly clear mouse/window input when mouse mode is off so normal shells
	// keep Windows Terminal's native QuickEdit selection and scrollback intact.
	baseRawIn := (origIn &^ (windows.ENABLE_ECHO_INPUT |
		windows.ENABLE_LINE_INPUT |
		windows.ENABLE_PROCESSED_INPUT |
		enableMouseInput |
		enableWindowInput)) | enableVirtualTerminalInput
	if mouseEnabled {
		// In conhost/OpenConsole (SetConsoleInputModeImpl), ENABLE_MOUSE_INPUT is ignored
		// while CONSOLE_QUICK_EDIT_MODE is set, and private flags only take effect when
		// at least one private-mode bit (ENABLE_EXTENDED_FLAGS) is present.
		return (baseRawIn &^ enableQuickEditMode) | enableExtendedFlags | enableMouseInput | enableWindowInput
	}
	if (origIn & consolePrivateInputModes) != 0 {
		return baseRawIn | enableExtendedFlags
	}
	return baseRawIn
}

// computeConsoleOutputMode enables full VT output passthrough on the outer Windows
// console, including DISABLE_NEWLINE_AUTO_RETURN (0x0008). ConPTY emits bare LF (\n)
// after CSI <row>;<col>H cursor moves expecting standard VT semantics where LF moves
// strictly down without resetting the column to 1; omitting DISABLE_NEWLINE_AUTO_RETURN
// snaps bare LF back to column 1 and leaves 1-2 stale leftmost characters during TUI scroll.
func computeConsoleOutputMode(origOut uint32) uint32 {
	return origOut | windows.ENABLE_PROCESSED_OUTPUT | enableVirtualTerminalProcessing | disableNewlineAutoReturn
}

// enterRawConsole configures the current console for transparent 1:1 VT passthrough
// without altering Windows Terminal's mouse selection, scrollback, or keybindings
// (unless WT_MIRROR_MOUSE=always).
func enterRawConsole() *rawConsoleController {
	inH := windows.Handle(os.Stdin.Fd())
	outH := windows.Handle(os.Stdout.Fd())

	var origIn, origOut uint32
	if err := windows.GetConsoleMode(inH, &origIn); err != nil {
		return &rawConsoleController{}
	}
	if err := windows.GetConsoleMode(outH, &origOut); err != nil {
		return &rawConsoleController{}
	}

	origInCP, _, _ := procGetConsoleCP.Call()
	origOutCP, _, _ := procGetConsoleOutCP.Call()

	policy := resolveMouseModePolicy()
	initialMouse := policy == mousePolicyAlways
	newIn := computeConsoleInputMode(origIn, initialMouse)
	newOut := computeConsoleOutputMode(origOut)

	_ = windows.SetConsoleMode(inH, newIn)
	if err := windows.SetConsoleMode(outH, newOut); err != nil {
		_ = windows.SetConsoleMode(outH, origOut|windows.ENABLE_PROCESSED_OUTPUT|enableVirtualTerminalProcessing)
	}
	procSetConsoleCP.Call(65001)
	procSetConsoleOutCP.Call(65001)

	return &rawConsoleController{
		isConsole:        true,
		inH:              inH,
		outH:             outH,
		origIn:           origIn,
		origOut:          origOut,
		origInCP:         origInCP,
		origOutCP:        origOutCP,
		policy:           policy,
		mouseOn:          initialMouse,
		altProbeInterval: defaultAltMouseProbeInterval,
	}
}

func (c *rawConsoleController) IsConsole() bool {
	return c != nil && c.isConsole
}

// SetProcessRootPID binds the mirrored session's shell/root PID so auto mouse mode
// can verify whether an allowlisted mouse-capable TUI is running inside alt-screen.
func (c *rawConsoleController) SetProcessRootPID(pid uint32) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.rootPID = pid
	c.altProbeGen++
	c.altFalseStreak = 0
	c.altAllowCached = false
	c.altAllowCheckedAt = time.Time{}
	c.altAllowAsync.Store(false)
	c.altAllowHasSample.Store(false)
	c.mu.Unlock()
}

func (c *rawConsoleController) useAsyncProbeLocked() bool {
	return c.allowAltMouseFn == nil || c.forceAsyncProbe
}

func (c *rawConsoleController) triggerAsyncProbeLocked() {
	if c.restored {
		return
	}
	if c.altProbeWakeCh == nil {
		c.altProbeWakeCh = make(chan struct{}, 1)
	}
	if c.altProbeStopCh == nil {
		c.altProbeStopCh = make(chan struct{})
	}
	wakeCh := c.altProbeWakeCh
	stopCh := c.altProbeStopCh
	interval := c.probeIntervalLocked()
	c.altProbeOnce.Do(func() {
		go c.runAsyncMouseProbeLoop(wakeCh, stopCh, interval)
	})
	select {
	case wakeCh <- struct{}{}:
	default:
	}
}

const (
	defaultAltMouseBackoffMax        = 4 * time.Second
	altMouseFalseStreakBeforeBackoff = 2
)

func (c *rawConsoleController) effectiveProbeIntervalLocked() time.Duration {
	base := c.probeIntervalLocked()
	if c.mouseOn || c.altFalseStreak < altMouseFalseStreakBeforeBackoff {
		return base
	}
	maxBackoff := c.altProbeBackoffMax
	if maxBackoff <= 0 {
		maxBackoff = base * 8
		if base >= defaultAltMouseProbeInterval && maxBackoff < defaultAltMouseBackoffMax {
			maxBackoff = defaultAltMouseBackoffMax
		}
	}
	if maxBackoff < base {
		maxBackoff = base
	}
	shift := c.altFalseStreak - altMouseFalseStreakBeforeBackoff + 1
	if shift > 3 {
		shift = 3
	}
	dur := base << uint(shift)
	if dur > maxBackoff || dur <= 0 {
		dur = maxBackoff
	}
	return dur
}

func (c *rawConsoleController) runAsyncMouseProbeLoop(wakeCh <-chan struct{}, stopCh <-chan struct{}, interval time.Duration) {
	if interval <= 0 {
		interval = defaultAltMouseProbeInterval
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()

	resetTimer := func(d time.Duration) {
		if d <= 0 {
			d = interval
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}

	runProbe := func() time.Duration {
		c.mu.Lock()
		if c.restored || !c.tracker.AltScreen() {
			next := c.effectiveProbeIntervalLocked()
			c.mu.Unlock()
			return next
		}
		gen := c.altProbeGen
		pid := c.rootPID
		probeFn := c.allowAltMouseFn
		c.mu.Unlock()

		var allowed bool
		if probeFn != nil {
			allowed = probeFn()
		} else {
			allowed = hasMouseCapableTUIInTree(pid)
		}

		c.mu.Lock()
		defer c.mu.Unlock()
		if c.restored || c.altProbeGen != gen || !c.tracker.AltScreen() {
			return c.effectiveProbeIntervalLocked()
		}
		c.altAllowCached = allowed
		c.altAllowCheckedAt = c.nowLocked()
		c.altAllowAsync.Store(allowed)
		c.altAllowHasSample.Store(true)

		if allowed {
			c.altFalseStreak = 0
		} else if !c.mouseOn && c.altFalseStreak < 10 {
			// Non-allowlisted alt-screen TUI stayed mouse-off across probes: back off polling
			// interval (up to 4s) to eliminate idle 500ms CreateToolhelp32Snapshot CPU burn.
			c.altFalseStreak++
		}

		if c.policy == mousePolicyAuto && c.isConsole && c.tracker.AltScreen() && !c.tracker.ExplicitMouse() {
			if allowed {
				if !c.mouseOn {
					c.setMouseModeLocked(true)
				}
			} else if c.mouseOn {
				c.setMouseModeLocked(false)
				// Force-killed TUI exited without ?1049l: clear stale altScreen so normal
				// shell commands do not re-trigger mouse mode until a fresh ?1049h arrives.
				c.tracker.altScreen = false
				c.altProbeGen++
				c.altFalseStreak = 0
				c.altAllowCached = false
				c.altAllowCheckedAt = time.Time{}
				c.altAllowAsync.Store(false)
				c.altAllowHasSample.Store(false)
			}
		}
		return c.effectiveProbeIntervalLocked()
	}

	for {
		select {
		case <-stopCh:
			return
		case <-wakeCh:
			next := runProbe()
			resetTimer(next)
		case <-timer.C:
			c.mu.Lock()
			shouldPoll := !c.restored && c.isConsole && c.policy == mousePolicyAuto &&
				c.tracker.AltScreen() && !c.tracker.ExplicitMouse()
			next := c.effectiveProbeIntervalLocked()
			c.mu.Unlock()
			if shouldPoll {
				next = runProbe()
			}
			resetTimer(next)
		}
	}
}

func (c *rawConsoleController) applyInputModeLocked(mode uint32) bool {
	if c.setModeFn != nil {
		c.setModeFn(mode)
		return true
	}
	return windows.SetConsoleMode(c.inH, mode) == nil
}

func (c *rawConsoleController) writeStdoutLocked(b []byte) {
	if len(b) == 0 {
		return
	}
	if c.writeOutFn != nil {
		c.writeOutFn(b)
		return
	}
	_, _ = os.Stdout.Write(b)
}

func (c *rawConsoleController) setMouseModeLocked(enabled bool) {
	if c.restored || c.mouseOn == enabled {
		return
	}
	if c.applyInputModeLocked(computeConsoleInputMode(c.origIn, enabled)) {
		c.mouseOn = enabled
	}
}

func (c *rawConsoleController) nowLocked() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *rawConsoleController) probeIntervalLocked() time.Duration {
	if c.altProbeInterval > 0 {
		return c.altProbeInterval
	}
	return defaultAltMouseProbeInterval
}

func (c *rawConsoleController) checkAltMouseAllowedLocked() bool {
	if c.allowAltMouseFn != nil {
		return c.allowAltMouseFn()
	}
	return hasMouseCapableTUIInTree(c.rootPID)
}

// WriteStdout writes raw bytes to stdout serialized with mouse-mode transitions and Restore(),
// preventing interleaved VT/OSC sequences or post-Restore writes from background goroutines.
func (c *rawConsoleController) WriteStdout(b []byte) {
	if len(b) == 0 {
		return
	}
	if c == nil {
		_, _ = os.Stdout.Write(b)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restored {
		return
	}
	c.writeStdoutLocked(b)
}

// WriteWithMouseSync scans chunk for ConPTY-forwarded alternate-screen (?1049h/l, ?1047h/l,
// ?47h/l) and explicit mouse DECSET transitions, then updates the outer console input mode
// around the stdout write (enabling before write, disabling after write) under a single lock
// shared with Restore().
func (c *rawConsoleController) WriteWithMouseSync(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if c == nil {
		_, _ = os.Stdout.Write(chunk)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restored {
		return
	}
	if !c.isConsole {
		c.writeStdoutLocked(chunk)
		return
	}
	prevAlt := c.tracker.AltScreen()
	c.tracker.Feed(chunk)
	if c.policy == mousePolicyOff {
		c.writeStdoutLocked(chunk)
		return
	}
	if c.policy == mousePolicyAlways {
		if !c.mouseOn {
			c.setMouseModeLocked(true)
		}
		c.writeStdoutLocked(chunk)
		return
	}

	nextAlt := c.tracker.AltScreen()
	nextExplicit := c.tracker.ExplicitMouse()

	var wantMouse bool
	switch {
	case nextExplicit:
		wantMouse = true
	case !nextAlt:
		wantMouse = false
		if prevAlt {
			c.altProbeGen++
		}
		c.altFalseStreak = 0
		c.altAllowCached = false
		c.altAllowCheckedAt = time.Time{}
		c.altAllowAsync.Store(false)
		c.altAllowHasSample.Store(false)
	case c.policy == mousePolicyAlt:
		wantMouse = true
	default: // mousePolicyAuto
		now := c.nowLocked()
		if c.useAsyncProbeLocked() {
			// Hot path: NEVER call CreateToolhelp32Snapshot synchronously while holding c.mu.
			// Read cached atomic decision and asynchronously wake the background probe worker.
			wantMouse = c.altAllowAsync.Load()
			if !prevAlt {
				c.altFalseStreak = 0
			}
			if !prevAlt || !c.altAllowHasSample.Load() || c.altAllowCheckedAt.IsZero() || now.Sub(c.altAllowCheckedAt) >= c.effectiveProbeIntervalLocked() {
				c.triggerAsyncProbeLocked()
			}
		} else {
			if !prevAlt || c.altAllowCheckedAt.IsZero() || now.Sub(c.altAllowCheckedAt) >= c.probeIntervalLocked() {
				c.altAllowCached = c.checkAltMouseAllowedLocked()
				c.altAllowCheckedAt = now
			}
			wantMouse = c.altAllowCached
		}
	}

	if !c.mouseOn && wantMouse {
		c.setMouseModeLocked(true)
	}
	c.writeStdoutLocked(chunk)
	if c.mouseOn && !wantMouse {
		c.setMouseModeLocked(false)
		// If a force-killed TUI exited without emitting ?1049l, our 500ms process-tree
		// probe detected no mouse-capable TUI remains; clear stale altScreen so normal
		// shell commands (node/claude/etc.) do not re-trigger mouse mode or 500ms scans.
		if c.policy == mousePolicyAuto && nextAlt && !nextExplicit && (!c.useAsyncProbeLocked() || c.altAllowHasSample.Load()) {
			c.tracker.altScreen = false
			c.altProbeGen++
			c.altFalseStreak = 0
			c.altAllowCached = false
			c.altAllowCheckedAt = time.Time{}
			c.altAllowAsync.Store(false)
			c.altAllowHasSample.Store(false)
		}
	}
}

func (c *rawConsoleController) Restore() {
	if c == nil || !c.isConsole {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restored {
		return
	}
	wasMouseOn := c.mouseOn || c.tracker.ExplicitMouse()
	wasAlt := c.tracker.AltScreen()
	c.mouseOn = false
	c.restored = true
	if c.altProbeStopCh != nil {
		c.altProbeStopOnce.Do(func() {
			close(c.altProbeStopCh)
		})
	}
	if wasMouseOn {
		// Clear DECSET mouse reporting on the outer terminal before restoring console modes
		// so an abruptly terminated TUI never leaves mouse sequences leaking into the parent shell.
		c.writeStdoutLocked([]byte("\x1b[?1000;1002;1003;1006l"))
	}
	if wasAlt {
		// Exit alternate screen buffer so abrupt detach/kill does not leave the host terminal stuck in alt-screen.
		c.writeStdoutLocked([]byte("\x1b[?1049l"))
	}
	restoreIn := c.origIn
	if (restoreIn & consolePrivateInputModes) != 0 {
		restoreIn |= enableExtendedFlags
	}
	c.applyInputModeLocked(restoreIn)
	if c.setModeFn == nil {
		_ = windows.SetConsoleMode(c.outH, c.origOut)
		if c.origInCP != 0 {
			procSetConsoleCP.Call(c.origInCP)
		}
		if c.origOutCP != 0 {
			procSetConsoleOutCP.Call(c.origOutCP)
		}
	}
}

func getConsoleSize() (cols, rows uint16, ok bool) {
	outH := windows.Handle(os.Stdout.Fd())
	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(outH, &info); err != nil {
		return 120, 30, false
	}
	w := info.Window.Right - info.Window.Left + 1
	h := info.Window.Bottom - info.Window.Top + 1
	if w <= 0 {
		w = 120
	}
	if h <= 0 {
		h = 30
	}
	return uint16(w), uint16(h), true
}

func watchLocalResize(done <-chan struct{}, initialCols, initialRows uint16, onResize func(cols, rows uint16)) {
	lastCols, lastRows := initialCols, initialRows
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			c, r, ok := getConsoleSize()
			if ok && (c != lastCols || r != lastRows) {
				lastCols, lastRows = c, r
				onResize(c, r)
			}
		}
	}
}

func notifyTerminateSignals(ch chan<- os.Signal) {
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
}
