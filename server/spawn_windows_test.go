//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestConfigureHiddenAndDetachedCmdFlags(t *testing.T) {
	c1 := exec.Command("cmd.exe", "/c", "exit 0")
	configureHiddenCmd(c1)
	if c1.SysProcAttr == nil || !c1.SysProcAttr.HideWindow {
		t.Fatalf("configureHiddenCmd must set HideWindow=true")
	}
	if c1.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("configureHiddenCmd must set CREATE_NO_WINDOW")
	}
	if c1.SysProcAttr.CreationFlags&windows.DETACHED_PROCESS != 0 {
		t.Fatalf("configureHiddenCmd must not combine CREATE_NO_WINDOW with DETACHED_PROCESS")
	}

	c2 := exec.Command("cmd.exe", "/c", "exit 0")
	configureDetachedDaemonCmd(c2)
	if c2.SysProcAttr == nil || !c2.SysProcAttr.HideWindow {
		t.Fatalf("configureDetachedDaemonCmd must set HideWindow=true")
	}
	if c2.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("configureDetachedDaemonCmd must set CREATE_NO_WINDOW")
	}
	if c2.SysProcAttr.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("configureDetachedDaemonCmd must set CREATE_NEW_PROCESS_GROUP")
	}
	if c2.SysProcAttr.CreationFlags&windows.DETACHED_PROCESS != 0 {
		t.Fatalf("configureDetachedDaemonCmd must not combine CREATE_NO_WINDOW with DETACHED_PROCESS")
	}
}

func TestStartManagedWebServiceAfterStopSkipsSchtasks(t *testing.T) {
	restarted, desc := startManagedWebServiceAfterStop(`C:\Users\demo\bin\iflyterm.exe`)
	if restarted || desc != "" {
		t.Fatalf("expected Windows startManagedWebServiceAfterStop to skip schtasks /Run, got (%v, %q)", restarted, desc)
	}
}

func TestShouldUseDesktopWTSpawn(t *testing.T) {
	t.Setenv("IFLYTERM_SPAWN_MODE", "")
	if shouldUseDesktopWTSpawn() {
		t.Fatalf("expected headless background spawn by default")
	}
	t.Setenv("IFLYTERM_SPAWN_MODE", "headless")
	if shouldUseDesktopWTSpawn() {
		t.Fatalf("expected headless spawn for IFLYTERM_SPAWN_MODE=headless")
	}
	for _, val := range []string{"wt", "WT", "desktop", "window"} {
		t.Setenv("IFLYTERM_SPAWN_MODE", val)
		if !shouldUseDesktopWTSpawn() {
			t.Fatalf("expected desktop WT spawn for IFLYTERM_SPAWN_MODE=%q", val)
		}
	}
}

func TestSanitizeDesktopTabTitle(t *testing.T) {
	if got := sanitizeDesktopTabTitle("", 42); got != "iFlyTerm #42" {
		t.Fatalf("empty title fallback = %q, want %q", got, "iFlyTerm #42")
	}
	if got := sanitizeDesktopTabTitle("dev; new-tab \"cmd.exe\"\r\n", 9); strings.ContainsAny(got, ";\"\r\n") {
		t.Fatalf("sanitized title must strip semicolons, quotes, and control chars, got %q", got)
	}
	if got := sanitizeDesktopTabTitle("---", 11); got != "iFlyTerm #11" {
		t.Fatalf("all-dashes title should fallback to default, got %q", got)
	}
	if got := sanitizeDesktopTabTitle("--suppressApplicationTitle", 12); strings.HasPrefix(got, "-") {
		t.Fatalf("sanitized title must not begin with dash, got %q", got)
	}
	longTitle := strings.Repeat("中", 80)
	got := sanitizeDesktopTabTitle(longTitle, 7)
	if len([]rune(got)) != 60 || !strings.HasSuffix(got, "…") {
		t.Fatalf("expected truncated 60-rune title with ellipsis, got len=%d %q", len([]rune(got)), got)
	}
}

func TestOpenSessionInDesktopTerminalValidation(t *testing.T) {
	if err := openSessionInDesktopTerminal(SessionInfo{PID: 0}); err == nil {
		t.Fatalf("expected error for zero PID")
	}
}

func TestHandleOpenSessionInDesktopTerminal(t *testing.T) {
	live := []liveSession{
		{Info: SessionInfo{PID: 12345, Title: "backend-worker", Headless: true}},
	}
	listFn := func() []liveSession { return live }

	t.Run("method_not_allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/open-terminal?pid=12345", nil)
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(SessionInfo) error { return nil })
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status=%d, want 405", rec.Code)
		}
	})

	t.Run("missing_pid", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/open-terminal", bytes.NewBufferString(`{}`))
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(SessionInfo) error { return nil })
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rec.Code)
		}
	})

	t.Run("reject_astudio_virtual_pid", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/open-terminal", bytes.NewBufferString(fmt.Sprintf(`{"pid":%d}`, astudioVirtualPIDMin+1)))
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(SessionInfo) error { return nil })
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rec.Code)
		}
	})

	t.Run("not_found", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/open-terminal", bytes.NewBufferString(`{"pid":99999}`))
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(SessionInfo) error { return nil })
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d, want 404", rec.Code)
		}
	})

	t.Run("unsupported_returns_501", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/open-terminal", bytes.NewBufferString(`{"pid":12345}`))
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(SessionInfo) error {
			return fmt.Errorf("%w: unix", errDesktopTerminalUnsupported)
		})
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("status=%d, want 501", rec.Code)
		}
	})

	t.Run("success", func(t *testing.T) {
		var opened SessionInfo
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/open-terminal", bytes.NewBufferString(`{"pid":12345}`))
		handleOpenSessionInDesktopTerminal(rec, req, listFn, func(info SessionInfo) error {
			opened = info
			return nil
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if opened.PID != 12345 {
			t.Fatalf("opened PID=%d, want 12345", opened.PID)
		}
		var resp struct {
			OK       bool   `json:"ok"`
			PID      uint32 `json:"pid"`
			Headless bool   `json:"headless"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !resp.OK || resp.PID != 12345 || !resp.Headless {
			t.Fatalf("unexpected response: %+v", resp)
		}
	})
}

func TestConPTYJobObjectAllowsBreakaway(t *testing.T) {
	job, err := createConPTYJobObject()
	if err != nil {
		t.Fatalf("createConPTYJobObject: %v", err)
	}
	defer windows.CloseHandle(job)

	var got windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	var retLen uint32
	if err := windows.QueryInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&got)),
		uint32(unsafe.Sizeof(got)),
		&retLen,
	); err != nil {
		t.Fatalf("QueryInformationJobObject: %v", err)
	}
	flags := got.BasicLimitInformation.LimitFlags
	if flags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Fatalf("expected JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE to be set, got flags=0x%x", flags)
	}
	if flags&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK == 0 {
		t.Fatalf("expected JOB_OBJECT_LIMIT_BREAKAWAY_OK to be set, got flags=0x%x", flags)
	}
	if flags&windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK != 0 {
		t.Fatalf("expected JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK to remain unset, got flags=0x%x", flags)
	}
	if retLen != uint32(unsafe.Sizeof(got)) {
		t.Fatalf("unexpected QueryInformationJobObject retLen=%d, want %d", retLen, unsafe.Sizeof(got))
	}
}
