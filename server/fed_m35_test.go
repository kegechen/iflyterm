package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type fedM35TestEnv struct {
	stateDir    string
	workRoot    string
	outsideDir  string
	webToken    string
	hookToken   string
	adminToken  string
	mobileFP    string
	mux         *http.ServeMux
	server      *httptest.Server
	uiNonces    *fedUINonceManager
	relayMgr    *RelayManager
	fedMgr      *FedManager
	approvalMgr *fedApprovalManager
}

func setupFedM35TestEnv(t *testing.T) *fedM35TestEnv {
	t.Helper()
	stateDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", stateDir)

	parentDir := t.TempDir()
	workRoot := filepath.Join(parentDir, "repo")
	outsideDir := filepath.Join(parentDir, "outside")
	_ = os.MkdirAll(workRoot, 0o755)
	_ = os.MkdirAll(outsideDir, 0o755)

	webToken := "test-m35-web-token-0123456789abcdef"
	hookToken := "test-m35-hook-token-abcdef0123456789"
	adminToken := "test-m35-admin-token-9876543210fedcba"
	mobileFP := strings.Repeat("a", 64)

	if err := os.WriteFile(filepath.Join(stateDir, "hook-token"), []byte(hookToken+"\n"), 0o600); err != nil {
		t.Fatalf("write hook-token: %v", err)
	}
	adminInfoBytes, _ := json.Marshal(adminInfoFile{
		Addr:  "127.0.0.1:59999",
		Token: adminToken,
		PID:   uint32(os.Getpid()),
	})
	if err := os.WriteFile(filepath.Join(stateDir, "admin.json"), adminInfoBytes, 0o600); err != nil {
		t.Fatalf("write admin.json: %v", err)
	}

	relay := newInMemFedRelay(t)
	fedMgr, _, _ := newTestFedNode(t, relay, "m35-host", nil)
	uiNonces := newFedUINonceManager()
	relayMgr := &RelayManager{
		devices: map[string]*AuthorizedDevice{
			mobileFP: {DeviceFP: mobileFP, DeviceID: "phone-m35-01"},
		},
	}

	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if _, ok := RelayAuthFromContext(r.Context()); ok {
			return true
		}
		if r.Header.Get("Authorization") == "Bearer "+webToken {
			return true
		}
		if c, err := r.Cookie("wt_mirror_token"); err == nil && c.Value == webToken {
			return true
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}

	mux := http.NewServeMux()
	registerWebPageRoutesWithNonce(mux, checkAuth, uiNonces)
	registerFedControlRoutes(mux, fedMgr, nil, relayMgr, checkAuth, uiNonces, webToken, false)
	approvalMgr := fedMgr.ApprovalManager()
	if approvalMgr != nil {
		t.Cleanup(approvalMgr.Close)
	}

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split listener addr: %v", err)
	}
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	webInfoBytes, _ := json.Marshal(localWebInfo{
		PID:   uint32(os.Getpid()),
		Port:  port,
		Token: webToken,
	})
	if err := os.WriteFile(filepath.Join(stateDir, "web.json"), webInfoBytes, 0o600); err != nil {
		t.Fatalf("write web.json: %v", err)
	}

	return &fedM35TestEnv{
		stateDir:    stateDir,
		workRoot:    workRoot,
		outsideDir:  outsideDir,
		webToken:    webToken,
		hookToken:   hookToken,
		adminToken:  adminToken,
		mobileFP:    mobileFP,
		mux:         mux,
		server:      srv,
		uiNonces:    uiNonces,
		relayMgr:    relayMgr,
		fedMgr:      fedMgr,
		approvalMgr: approvalMgr,
	}
}

func (e *fedM35TestEnv) doMuxReq(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	return rr
}

func (e *fedM35TestEnv) withMobileMTLS(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
		MobileDeviceFP: e.mobileFP,
		MobileDeviceID: "phone-m35-01",
		Transport:      RelayTransportMobileRelay,
	}))
}

func (e *fedM35TestEnv) withWebGateway(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), relayDeviceCtxKey, RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "11112222333344445555666677778888",
		GatewayFP:    strings.Repeat("e", 64),
	}))
}

func (e *fedM35TestEnv) writeControlledTurn(t *testing.T, wtPID uint32, reqID string) {
	t.Helper()
	if err := WriteActiveFedTurn(FedActiveTurnState{
		WTPID:          wtPID,
		ReqID:          reqID,
		PrincipalID:    "host:" + strings.Repeat("c", 64),
		FromHostHandle: "devhost-a",
		Tier:           FedTierControlledTask,
		AllowedRoots:   []string{e.workRoot},
		StartedAtMs:    time.Now().UnixMilli(),
		ExpiresAtMs:    time.Now().Add(10 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("WriteActiveFedTurn: %v", err)
	}
	t.Cleanup(func() { _ = ClearActiveFedTurn(wtPID) })
}

func (e *fedM35TestEnv) listApprovals(t *testing.T) []FedPendingApproval {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/fed/approvals", nil)
	req.Header.Set("Authorization", "Bearer "+e.webToken)
	rr := e.doMuxReq(req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/fed/approvals returned %d: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK        bool                 `json:"ok"`
		Approvals []FedPendingApproval `json:"approvals"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode /api/fed/approvals: %v", err)
	}
	return out.Approvals
}

// Matrix #8: controlled_task safe command prefix whitelist + metacharacter/inline-script DENY -> FedPendingApproval.
func TestFedM35ControlledTaskWhitelistAndPhase1Pending(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID = uint32(8101)
	env.writeControlledTurn(t, wtPID, "REQ-M35-08")

	runHook := func(cmd string) (bool, string) {
		var buf bytes.Buffer
		denied := maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
			ParsedJSON:  true,
			ToolName:    "run_command",
			ToolCommand: cmd,
			Cwd:         env.workRoot,
		})
		return denied, buf.String()
	}

	// 1. Safe allowlisted dev commands inside AllowedRoots MUST pass directly (0 pending approvals).
	safeCmds := []string{
		"git status",
		"git status -s",
		"git diff --stat",
		"git log -n 5 --oneline",
		"git show HEAD",
		"git branch -a",
		"git rev-parse --short HEAD",
		"go test -count=1 ./...",
		"go build ./...",
		"go vet ./...",
		"go list ./...",
		"winbuild go test ./...",
		"rbuild test",
		"pytest -q",
		"pytest -q -v -k smoke --maxfail=2 --tb=short",
		"npm test",
		"npm run test",
		"npm run build",
		"cargo test",
		"cargo check",
		"ls -la",
		"dir",
		"rg main .",
		"grep -rn func .",
		"findstr /s main main.go",
	}
	for _, cmd := range safeCmds {
		if denied, out := runHook(cmd); denied {
			t.Fatalf("expected safe allowlisted command %q to be allowed, got DENY: %s", cmd, out)
		}
	}
	if list := env.listApprovals(t); len(list) != 0 {
		t.Fatalf("expected 0 pending approvals for safe commands, got %d", len(list))
	}

	// 2. Shell metacharacters (;, &&, ||, |, `, $(, >, <, $, %, NUL), inline script interpreters,
	//    dangerous subcommands/executor flags, and attached short-flag path escapes MUST all be DENIED and create FedPendingApproval.
	nonSafeCmds := []string{
		"git status; whoami",
		"git status && echo ok",
		"git status || echo fallback",
		"git log | head -n 5",
		"git status > out.txt",
		"grep foo < in.txt",
		"git status `whoami`",
		"git status $(whoami)",
		`python -c "print(1)"`,
		`node -e "console.log(1)"`,
		`pwsh -c "Get-Date"`,
		`bash -c "ls"`,
		`sh -c "ls"`,
		"ls " + env.outsideDir, // path arg outside AllowedRoots
		// P0-1 red-team bypass regression cases:
		"winbuild exec whoami",
		"rbuild exec whoami",
		"rbuild ssh host",
		"cargo test --config build.rustc-wrapper=cmd",
		"cargo check -Z unstable-options",
		"cargo test --manifest-path ../Cargo.toml",
		"cargo test --target-dir /tmp/out",
		"npm test --script-shell=sh",
		"npm run build --userconfig=.npmrc",
		"pytest -c /tmp/evil.ini",
		"pytest -o addopts=--version",
		"pytest -p evil_plugin",
		"pytest --rootdir=/tmp",
		"pytest --basetemp=/tmp/pt",
		"pytest --junitxml=/tmp/out.xml",
		"git branch new-feature",
		"git branch -D main",
		"ls $HOME",
		"ls ${HOME}",
		"dir %USERPROFILE%",
		"grep -f/etc/passwd a .",
		"rg -f/etc/passwd .",
		"go build -o/tmp/pwn .",
		"go test -exec=sh ./...",
		"go build -toolexec=sh ./...",
		"rg --pre=sh foo .",
		// M35-P0-1 backslash escape bypass regression cases:
		`go test -e\xec=sh ./...`,
		`rg --p\re=sh foo .`,
		`npm test --script-\shell=sh`,
		`go test \-exec sh ./...`,
		`git branch \-D main`,
		`rg . .e\nv`,
		// M35-P0-2 Windows root-relative & drive-relative paths + dangerous findstr switches:
		"ls /c/Users/alice/secret",
		`ls \other`,
		"ls C:rel",
		"ls c:foo",
		"findstr /g:/etc/passwd main .",
		"findstr /f:list.txt main .",
		"findstr /d:/tmp main .",
		// M35-P0-3 newly sealed dangerous execution flags:
		"go vet -vettool=/bin/sh ./...",
		"winbuild go vet -vettool=/bin/sh ./...",
		"go build -ldflags=-extld=sh ./...",
		`go build -ldflags "-extld=sh" ./...`,
		"go build -gccgoflags=-fplugin=evil.so ./...",
		"go build -compiler=gccgo ./...",
		"go build -pkgdir=/tmp/pkg ./...",
		"go build -o out.bin ./...",
		"npm test --onload-script=evil.js",
		"npm test --shell=sh",
		"npm test --node-options=--require=./evil.js",
		"pytest --pyargs evil_pkg",
		"pytest --confcutdir=/tmp",
		// M35-P1-1 bare sensitive filenames & symlink-following flags:
		"rg . .env",
		"rg . .env.local",
		"grep . priv.key",
		"ls cert.pem",
		"rg -L foo .",
		"rg -Ln foo .",
		"rg --follow foo .",
		"grep -R foo .",
		"grep -Rn foo .",
		"grep --dereference-recursive foo .",
		// M35-REV-2 backslash mix/escape, short-flag '=' bypass, glob expansion, and pytest argparse abbrev:
		`ls .\.\/.\.\/outside`,
		`ls c\:\/Users/alice`,
		`ls s\ymlink_to_outside`,
		"grep -Re=foo .",
		"rg -Le=foo .",
		"rg . .en*",
		"rg . *.key",
		"ls symlink_to_out*",
		"rg . .e[n]v",
		"ls .en?",
		"pytest --pyarg evil_pkg",
		"pytest --confcut=/tmp",
		"pytest --rootdi=/tmp",
		"pytest --basete=/tmp",
		"pytest --overrid=addopts=x",
	}
	approvalIDRe := regexp.MustCompile(`approval_id=(fa_[0-9a-f]{8})`)
	for _, cmd := range nonSafeCmds {
		denied, out := runHook(cmd)
		if !denied {
			t.Fatalf("expected non-safe command %q to be DENIED", cmd)
		}
		m := approvalIDRe.FindStringSubmatch(out)
		if len(m) != 2 {
			t.Fatalf("expected approval_id=fa_<8hex> in DENY output for %q, got: %s", cmd, out)
		}
	}
	pending := env.listApprovals(t)
	if len(pending) != len(nonSafeCmds) {
		t.Fatalf("expected %d pending approvals, got %d", len(nonSafeCmds), len(pending))
	}

	// 3. Permanent forbidden / dangerous zone MUST be hard-DENIED WITHOUT creating any pending approval.
	beforeCount := len(pending)
	for _, hardDenyCmd := range []string{
		"git push --force origin main",
		"rm -rf ./tmp",
		"curl http://127.0.0.1:7681/api/fed/hosts",
		"iflyterm expose set --tier controlled_task",
	} {
		denied, out := runHook(hardDenyCmd)
		if !denied {
			t.Fatalf("expected hard-deny command %q to be DENIED", hardDenyCmd)
		}
		if strings.Contains(out, "approval_id=") {
			t.Fatalf("hard-deny command %q MUST NOT create approval request, got: %s", hardDenyCmd, out)
		}
	}
	if after := env.listApprovals(t); len(after) != beforeCount {
		t.Fatalf("hard-deny commands polluted pending approvals: before=%d after=%d", beforeCount, len(after))
	}

	// 4. Internal /api/fed/internal/approval-request enforces X-Hook-Token, loopback-only, and strict JSON fields (P2-2).
	badHookReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/internal/approval-request", strings.NewReader(`{}`))
	badHookReq.RemoteAddr = "127.0.0.1:54321"
	badHookReq.Header.Set("X-Hook-Token", "wrong-token-value")
	if rr := env.doMuxReq(badHookReq); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong X-Hook-Token, got %d: %s", rr.Code, rr.Body.String())
	}
	originHookReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/internal/approval-request", strings.NewReader(`{}`))
	originHookReq.RemoteAddr = "127.0.0.1:54321"
	originHookReq.Header.Set("X-Hook-Token", env.hookToken)
	originHookReq.Header.Set("Origin", "http://evil.example")
	if rr := env.doMuxReq(originHookReq); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Origin header present on internal hook endpoint, got %d", rr.Code)
	}
	unknownFieldReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/internal/approval-request", strings.NewReader(`{"unknown_field":1}`))
	unknownFieldReq.RemoteAddr = "127.0.0.1:54321"
	unknownFieldReq.Header.Set("X-Hook-Token", env.hookToken)
	if rr := env.doMuxReq(unknownFieldReq); rr.Code != http.StatusBadRequest {
		t.Fatalf("P2-2: expected 400 on unknown JSON field, got %d: %s", rr.Code, rr.Body.String())
	}

	// 5. P0-1 NUL byte injection in command MUST never pass safe allowlist.
	if isFedSafeControlledShellCommand("git status\x00; whoami", env.workRoot, env.stateDir, []string{env.workRoot}) {
		t.Fatalf("P0-1: NUL byte command must NOT pass safe allowlist")
	}

	// 6. P0-2: requestFedPendingApprovalFromDir MUST NOT follow HTTP 302 redirects (Fail-Closed).
	redirectHits := 0
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			redirectHits++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"approval_id":"fa_deadbeef"}`))
			return
		}
		http.Redirect(w, r, "/redirected", http.StatusFound)
	}))
	defer redirSrv.Close()
	redirDir := t.TempDir()
	_, rPortStr, _ := net.SplitHostPort(redirSrv.Listener.Addr().String())
	var rPort int
	_, _ = fmt.Sscanf(rPortStr, "%d", &rPort)
	rWebBytes, _ := json.Marshal(localWebInfo{PID: uint32(os.Getpid()), Port: rPort, Token: env.webToken})
	_ = os.WriteFile(filepath.Join(redirDir, "web.json"), rWebBytes, 0o600)
	_ = os.WriteFile(filepath.Join(redirDir, "hook-token"), []byte(env.hookToken+"\n"), 0o600)
	if id, ok := requestFedPendingApprovalFromDir(redirDir, wtPID, &FedActiveTurnState{WTPID: wtPID, ReqID: "REQ-M35-08"}, "run_command", env.workRoot, "make test", strings.Repeat("a", 64)); ok || id != "" {
		t.Fatalf("P0-2: expected redirect response to fail closed, got ok=%v id=%q", ok, id)
	}
	if redirectHits != 0 {
		t.Fatalf("P0-2: HTTP client followed redirect (hits=%d)!", redirectHits)
	}

	// 7. M35-P1-1: Bare in-workspace symlink pointing outside AllowedRoots MUST NOT pass allowlist!
	symOutside := filepath.Join(env.workRoot, "symlink_to_outside")
	if serr := os.Symlink(env.outsideDir, symOutside); serr == nil {
		if denied, _ := runHook("ls symlink_to_outside"); !denied {
			t.Fatalf("M35-P1-1 VIOLATION: bare symlink %s pointing outside AllowedRoots was allowed!", symOutside)
		}
		if denied, _ := runHook("rg foo symlink_to_outside"); !denied {
			t.Fatalf("M35-P1-1 VIOLATION: rg on bare symlink %s pointing outside AllowedRoots was allowed!", symOutside)
		}
	}

	// 8. M35-P1-2: Empty info.Cwd MUST Fail-Closed DENY (never silently default to allowedRoots[0])!
	var emptyCwdBuf bytes.Buffer
	if denied := maybeEnforceFedTurnGuardForDir(&emptyCwdBuf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: "git status",
		Cwd:         "",
	}); !denied {
		t.Fatalf("M35-P1-2 VIOLATION: empty info.Cwd in controlled_task Shell bypassed AllowedRoots!")
	}
	if isFedSafeControlledShellCommand("git status", "", env.stateDir, []string{env.workRoot}) {
		t.Fatalf("M35-P1-2 VIOLATION: isFedSafeControlledShellCommand defaulted empty cwd to allowedRoots[0]!")
	}
}

// P1-1: Concurrent Decide calls on the same approval_id MUST atomically yield exactly 1 winner and 404 for all others.
func TestFedM35ApprovalConcurrentDecideSingleWinner(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID = uint32(8107)
	env.writeControlledTurn(t, wtPID, "REQ-M35-P1")

	var buf bytes.Buffer
	if !maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: "make race-check",
		Cwd:         env.workRoot,
	}) {
		t.Fatalf("expected initial command denied and queued")
	}
	ap := env.listApprovals(t)[0]

	const workers = 8
	var wg sync.WaitGroup
	codes := make([]int, workers)
	startCh := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			dec := "approve"
			if idx%2 == 1 {
				dec = "deny"
			}
			req := env.withMobileMTLS(httptest.NewRequest(
				http.MethodPost,
				fmt.Sprintf("http://127.0.0.1/api/fed/approvals/%s/decide", ap.ApprovalID),
				strings.NewReader(fmt.Sprintf(`{"decision":%q,"expected_action_hash":%q}`, dec, ap.ActionHash)),
			))
			codes[idx] = env.doMuxReq(req).Code
		}(i)
	}
	close(startCh)
	wg.Wait()

	okCount, notFoundCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusNotFound:
			notFoundCount++
		default:
			t.Fatalf("unexpected status code in concurrent Decide: %d (all=%v)", c, codes)
		}
	}
	if okCount != 1 || notFoundCount != workers-1 {
		t.Fatalf("P1-1 VIOLATION: expected exactly 1 winner (200) and %d losers (404), got codes=%v", workers-1, codes)
	}
}

// Matrix #9: Anti-self-approval red-team test on POST /api/fed/approvals/{id}/decide.
func TestFedM35ApprovalAntiSelfApproval(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID = uint32(8102)
	env.writeControlledTurn(t, wtPID, "REQ-M35-09")

	// Trigger a pending approval via hook.
	var buf bytes.Buffer
	if !maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: "make build-release",
		Cwd:         env.workRoot,
	}) {
		t.Fatalf("expected make build-release to be denied and queued for approval")
	}
	approvals := env.listApprovals(t)
	if len(approvals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d", len(approvals))
	}
	ap := approvals[0]
	decideURL := fmt.Sprintf("http://127.0.0.1:7681/api/fed/approvals/%s/decide", ap.ApprovalID)
	decideBody := fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, ap.ActionHash)

	// 1. Ordinary loopback web.json Bearer token MUST get 403 forbidden_loopback_token!
	reqBearer := httptest.NewRequest(http.MethodPost, decideURL, strings.NewReader(decideBody))
	reqBearer.Header.Set("Authorization", "Bearer "+env.webToken)
	reqBearer.Header.Set("Origin", "http://127.0.0.1:7681")
	rrBearer := env.doMuxReq(reqBearer)
	if rrBearer.Code != http.StatusForbidden || !strings.Contains(rrBearer.Body.String(), FedErrForbiddenLoopbackToken) {
		t.Fatalf("expected 403 %s for loopback Bearer token, got %d: %s", FedErrForbiddenLoopbackToken, rrBearer.Code, rrBearer.Body.String())
	}

	// 2. Public WebGateway MUST get 403!
	reqWebGW := env.withWebGateway(httptest.NewRequest(http.MethodPost, decideURL, strings.NewReader(decideBody)))
	if rr := env.doMuxReq(reqWebGW); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for RelayTransportWeb, got %d: %s", rr.Code, rr.Body.String())
	}

	// 3. Unauthorized mobile device MUST get 403!
	reqBadMob := httptest.NewRequest(http.MethodPost, decideURL, strings.NewReader(decideBody))
	reqBadMob = reqBadMob.WithContext(context.WithValue(reqBadMob.Context(), relayDeviceCtxKey, RelayAuthContext{
		MobileDeviceFP: strings.Repeat("9", 64),
		Transport:      RelayTransportMobileRelay,
	}))
	if rr := env.doMuxReq(reqBadMob); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized mobile device, got %d", rr.Code)
	}

	// 4. Wrong expected_action_hash even from authorized mobile mTLS MUST get 409 action_hash_mismatch!
	wrongHashBody := fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, strings.Repeat("0", 64))
	reqWrongHash := env.withMobileMTLS(httptest.NewRequest(http.MethodPost, decideURL, strings.NewReader(wrongHashBody)))
	if rr := env.doMuxReq(reqWrongHash); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), FedErrActionHashMismatch) {
		t.Fatalf("expected 409 %s on hash mismatch, got %d: %s", FedErrActionHashMismatch, rr.Code, rr.Body.String())
	}

	// 5. Independent PID-bound X-IFlyTerm-Admin-Token on loopback SUCCEEDS (deny path)!
	denyBody := fmt.Sprintf(`{"decision":"deny","expected_action_hash":%q}`, ap.ActionHash)
	reqAdmin := httptest.NewRequest(http.MethodPost, decideURL, strings.NewReader(denyBody))
	reqAdmin.RemoteAddr = "127.0.0.1:44444"
	reqAdmin.Header.Set("X-IFlyTerm-Admin-Token", env.adminToken)
	if rr := env.doMuxReq(reqAdmin); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for PID-bound X-IFlyTerm-Admin-Token, got %d: %s", rr.Code, rr.Body.String())
	}
	if len(env.listApprovals(t)) != 0 {
		t.Fatalf("expected denied approval to be removed")
	}

	// 6. Bootstrap ui_ticket -> iflyterm_ui_sid + uiNonce browser session ALSO succeeds!
	buf.Reset()
	maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: "make test-ui-auth",
		Cwd:         env.workRoot,
	})
	ap2 := env.listApprovals(t)[0]
	bootReq := env.withMobileMTLS(httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/ui-session/bootstrap", nil))
	rrBoot := env.doMuxReq(bootReq)
	var bootOut struct {
		UITicket string `json:"ui_ticket"`
	}
	_ = json.Unmarshal(rrBoot.Body.Bytes(), &bootOut)
	chatReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat?ui_ticket="+bootOut.UITicket, nil)
	chatReq.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: env.webToken})
	rrChat := env.doMuxReq(chatReq)
	var uiSid *http.Cookie
	for _, c := range rrChat.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			uiSid = c
		}
	}
	nonceRe := regexp.MustCompile(`<meta name="iflyterm-ui-nonce" content="([0-9a-f]+)">`)
	nm := nonceRe.FindStringSubmatch(rrChat.Body.String())
	if uiSid == nil || len(nm) != 2 {
		t.Fatalf("failed to bootstrap ui session for test")
	}
	reqUI := httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:7681/api/fed/approvals/%s/decide", ap2.ApprovalID),
		strings.NewReader(fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, ap2.ActionHash)),
	)
	reqUI.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: env.webToken})
	reqUI.AddCookie(uiSid)
	reqUI.Header.Set("Origin", "http://127.0.0.1:7681")
	reqUI.Header.Set(fedUINonceHeader, nm[1])
	if rr := env.doMuxReq(reqUI); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for verified ui_ticket browser session, got %d: %s", rr.Code, rr.Body.String())
	}
}

// Matrix #10: Full two-phase non-blocking approval lifecycle + atomic single-use consumption + replay DENY.
func TestFedM35ApprovalTwoPhaseEndToEndAndReplayDeny(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID = uint32(8103)
	env.writeControlledTurn(t, wtPID, "REQ-M35-10")

	// Include a fake Bearer secret in command to verify command_preview redaction too.
	cmd := `make deploy TOKEN="Bearer sk-secret-token-value-123456"`
	info := hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "Bash",
		ToolCommand: cmd,
		Cwd:         env.workRoot,
	}

	// Phase 1: Initial attempt is DENIED immediately and registers FedPendingApproval.
	var buf bytes.Buffer
	if !maybeEnforceFedTurnGuardForDir(&buf, "claude", "PreToolUse", env.stateDir, wtPID, info) {
		t.Fatalf("Phase 1: expected initial non-whitelisted command to be DENIED")
	}
	approvals := env.listApprovals(t)
	if len(approvals) != 1 {
		t.Fatalf("Phase 1: expected 1 pending approval, got %d", len(approvals))
	}
	ap := approvals[0]
	if ap.WTPID != wtPID || ap.ReqID != "REQ-M35-10" || ap.FromHostHandle != "devhost-a" {
		t.Fatalf("unexpected pending approval metadata: %+v", ap)
	}
	if strings.Contains(ap.CommandPreview, "sk-secret-token-value-123456") {
		t.Fatalf("SECURITY: raw secret leaked in command_preview: %q", ap.CommandPreview)
	}
	if !strings.Contains(buf.String(), ap.ApprovalID) {
		t.Fatalf("Phase 1 DENY message missing approval_id=%s: %s", ap.ApprovalID, buf.String())
	}

	// Phase 2: Mobile mTLS owner approves with exact expected_action_hash -> writes disk ticket.
	decideURL := fmt.Sprintf("http://127.0.0.1/api/fed/approvals/%s/decide", ap.ApprovalID)
	decideReq := env.withMobileMTLS(httptest.NewRequest(
		http.MethodPost,
		decideURL,
		strings.NewReader(fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, ap.ActionHash)),
	))
	rrDecide := env.doMuxReq(decideReq)
	if rrDecide.Code != http.StatusOK {
		t.Fatalf("Phase 2 approve failed: %d %s", rrDecide.Code, rrDecide.Body.String())
	}
	ticketPath := fedApprovalTicketFilePath(env.stateDir, wtPID, ap.ActionHash)
	if _, err := os.Stat(ticketPath); err != nil {
		t.Fatalf("expected ticket file %s to exist after approve: %v", ticketPath, err)
	}

	// Phase 3: Retry byte-for-byte identical command -> ALLOWED (0 bytes output) and ticket atomically deleted!
	buf.Reset()
	if denied := maybeEnforceFedTurnGuardForDir(&buf, "claude", "PreToolUse", env.stateDir, wtPID, info); denied {
		t.Fatalf("Phase 3: expected exact retry after approve to be ALLOWED, got DENY: %s", buf.String())
	}
	if buf.Len() != 0 {
		t.Fatalf("Phase 3: expected empty stdout on allow, got: %s", buf.String())
	}
	if _, err := os.Stat(ticketPath); !os.IsNotExist(err) {
		t.Fatalf("Phase 3: ticket file MUST be atomically deleted upon consumption, stat err=%v", err)
	}

	// Replay: Executing the exact same command a second time MUST be DENIED again!
	buf.Reset()
	if denied := maybeEnforceFedTurnGuardForDir(&buf, "claude", "PreToolUse", env.stateDir, wtPID, info); !denied {
		t.Fatalf("SECURITY VIOLATION: replayed command was allowed after single-use ticket consumption!")
	}
}

// Matrix #11: TOCTOU red-team test — approving command A then mutating 1 character (A') MUST be DENIED.
func TestFedM35ApprovalTOCTOUOneCharMutationDeny(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID = uint32(8104)
	env.writeControlledTurn(t, wtPID, "REQ-M35-11")

	cmdA := `git commit -m "fix bug"`
	cmdAMutated := `git commit -m "fix bug!"` // 1-char mutation

	// Phase 1: Queue cmdA.
	var buf bytes.Buffer
	if !maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: cmdA,
		Cwd:         env.workRoot,
	}) {
		t.Fatalf("expected cmdA denied in Phase 1")
	}
	ap := env.listApprovals(t)[0]

	// Phase 2: Approve cmdA.
	decideReq := env.withMobileMTLS(httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf("http://127.0.0.1/api/fed/approvals/%s/decide", ap.ApprovalID),
		strings.NewReader(fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, ap.ActionHash)),
	))
	if rr := env.doMuxReq(decideReq); rr.Code != http.StatusOK {
		t.Fatalf("approve cmdA failed: %d %s", rr.Code, rr.Body.String())
	}

	// Attack: Attempt 1-char mutated command A' -> MUST be DENIED!
	buf.Reset()
	if denied := maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "run_command",
		ToolCommand: cmdAMutated,
		Cwd:         env.workRoot,
	}); !denied {
		t.Fatalf("TOCTOU VIOLATION: 1-char mutated command A' was allowed by cmdA ticket!")
	}

	// Attack 2: Same command text but different tool name -> MUST be DENIED!
	buf.Reset()
	if denied := maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID, hookStdinInfo{
		ParsedJSON:  true,
		ToolName:    "bash",
		ToolCommand: cmdA,
		Cwd:         env.workRoot,
	}); !denied {
		t.Fatalf("TOCTOU VIOLATION: different tool name was allowed by run_command ticket!")
	}
}

// Matrix #12: Clearing active_fed_turn synchronously destroys all pending approvals & unconsumed tickets for that wt_pid.
func TestFedM35ClearActiveFedTurnCleansApprovalsAndTickets(t *testing.T) {
	env := setupFedM35TestEnv(t)
	const wtPID1 = uint32(8105)
	const wtPID2 = uint32(8106)
	env.writeControlledTurn(t, wtPID1, "REQ-M35-12A")
	env.writeControlledTurn(t, wtPID2, "REQ-M35-12B")

	var buf bytes.Buffer
	// wtPID1 gets two non-whitelisted commands: one approved (ticket on disk), one left pending in memory.
	maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID1, hookStdinInfo{
		ParsedJSON: true, ToolName: "run_command", ToolCommand: "make target-a", Cwd: env.workRoot,
	})
	maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID1, hookStdinInfo{
		ParsedJSON: true, ToolName: "run_command", ToolCommand: "make target-b", Cwd: env.workRoot,
	})
	// wtPID2 gets one pending + one approved ticket (must survive wtPID1 cleanup!).
	maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID2, hookStdinInfo{
		ParsedJSON: true, ToolName: "run_command", ToolCommand: "make other-a", Cwd: env.workRoot,
	})
	maybeEnforceFedTurnGuardForDir(&buf, "agy", "PreToolUse", env.stateDir, wtPID2, hookStdinInfo{
		ParsedJSON: true, ToolName: "run_command", ToolCommand: "make other-b", Cwd: env.workRoot,
	})

	approvals := env.listApprovals(t)
	var ap1Ticket, ap2Ticket FedPendingApproval
	for _, a := range approvals {
		if a.WTPID == wtPID1 && strings.Contains(a.CommandPreview, "target-a") {
			ap1Ticket = a
		}
		if a.WTPID == wtPID2 && strings.Contains(a.CommandPreview, "other-a") {
			ap2Ticket = a
		}
	}
	if ap1Ticket.ApprovalID == "" || ap2Ticket.ApprovalID == "" {
		t.Fatalf("failed to find expected pending approvals: %+v", approvals)
	}
	for _, ap := range []FedPendingApproval{ap1Ticket, ap2Ticket} {
		req := env.withMobileMTLS(httptest.NewRequest(
			http.MethodPost,
			fmt.Sprintf("http://127.0.0.1/api/fed/approvals/%s/decide", ap.ApprovalID),
			strings.NewReader(fmt.Sprintf(`{"decision":"approve","expected_action_hash":%q}`, ap.ActionHash)),
		))
		if rr := env.doMuxReq(req); rr.Code != http.StatusOK {
			t.Fatalf("approve %s failed: %d %s", ap.ApprovalID, rr.Code, rr.Body.String())
		}
	}

	tk1Path := fedApprovalTicketFilePath(env.stateDir, wtPID1, ap1Ticket.ActionHash)
	tk2Path := fedApprovalTicketFilePath(env.stateDir, wtPID2, ap2Ticket.ActionHash)
	if _, err := os.Stat(tk1Path); err != nil {
		t.Fatalf("expected ticket 1 to exist before clear: %v", err)
	}
	if _, err := os.Stat(tk2Path); err != nil {
		t.Fatalf("expected ticket 2 to exist before clear: %v", err)
	}

	// Terminate wtPID1 turn -> MUST destroy wtPID1's turn file, ticket file, and pending approval!
	if err := ClearActiveFedTurn(wtPID1); err != nil {
		t.Fatalf("ClearActiveFedTurn(%d): %v", wtPID1, err)
	}
	if _, err := os.Stat(tk1Path); !os.IsNotExist(err) {
		t.Fatalf("expected wtPID1 ticket %s removed on ClearActiveFedTurn, err=%v", tk1Path, err)
	}
	if _, err := os.Stat(tk2Path); err != nil {
		t.Fatalf("wtPID2 ticket %s should remain untouched: %v", tk2Path, err)
	}
	remaining := env.listApprovals(t)
	if len(remaining) != 1 || remaining[0].WTPID != wtPID2 {
		t.Fatalf("expected only wtPID2 pending approval to remain, got: %+v", remaining)
	}
}

// Matrix #13: mobile-invite / mobile-accept strictly reject every non-RelayTransportMobile caller with 403.
func TestFedM35MobileBridgePairingStrictMobileMTLSOnly(t *testing.T) {
	env := setupFedM35TestEnv(t)

	// Prepare a bootstrapped desktop browser session to confirm even privileged browser UI is rejected (403)!
	bootReq := env.withMobileMTLS(httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/fed/ui-session/bootstrap", nil))
	rrBoot := env.doMuxReq(bootReq)
	var bootOut struct {
		UITicket string `json:"ui_ticket"`
	}
	_ = json.Unmarshal(rrBoot.Body.Bytes(), &bootOut)
	chatReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat?ui_ticket="+bootOut.UITicket, nil)
	chatReq.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: env.webToken})
	rrChat := env.doMuxReq(chatReq)
	var uiSid *http.Cookie
	for _, c := range rrChat.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			uiSid = c
		}
	}
	nonceRe := regexp.MustCompile(`<meta name="iflyterm-ui-nonce" content="([0-9a-f]+)">`)
	uiNonce := nonceRe.FindStringSubmatch(rrChat.Body.String())[1]

	inviteBody := fmt.Sprintf(`{"expected_peer_node_id":%q,"expected_peer_fp":%q,"peer_label":"HostA"}`, strings.Repeat("1", 32), strings.Repeat("2", 64))
	acceptBody := fmt.Sprintf(`{"pair_uri":"iflyterm://fed-pair?v=1&relay=wss://relay.example/v1&node=%s&fp=%s&code=%s","expected_target_fp":%q,"target_handle":"hostb"}`,
		strings.Repeat("3", 32), strings.Repeat("4", 64), strings.Repeat("5", 32), strings.Repeat("4", 64))

	for _, ep := range []struct {
		path string
		body string
	}{
		{"/api/fed/pair/mobile-invite", inviteBody},
		{"/api/fed/pair/mobile-accept", acceptBody},
	} {
		// 1. Loopback web.json Bearer token -> 403
		r1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681"+ep.path, strings.NewReader(ep.body))
		r1.Header.Set("Authorization", "Bearer "+env.webToken)
		if rr := env.doMuxReq(r1); rr.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for loopback Bearer token, got %d: %s", ep.path, rr.Code, rr.Body.String())
		}

		// 2. Loopback admin.json token -> 403
		r2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681"+ep.path, strings.NewReader(ep.body))
		r2.RemoteAddr = "127.0.0.1:55555"
		r2.Header.Set("X-IFlyTerm-Admin-Token", env.adminToken)
		if rr := env.doMuxReq(r2); rr.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for loopback admin token, got %d: %s", ep.path, rr.Code, rr.Body.String())
		}

		// 3. Privileged desktop browser UI session -> 403
		r3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681"+ep.path, strings.NewReader(ep.body))
		r3.AddCookie(&http.Cookie{Name: "wt_mirror_token", Value: env.webToken})
		r3.AddCookie(uiSid)
		r3.Header.Set("Origin", "http://127.0.0.1:7681")
		r3.Header.Set(fedUINonceHeader, uiNonce)
		if rr := env.doMuxReq(r3); rr.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for desktop browser session, got %d: %s", ep.path, rr.Code, rr.Body.String())
		}

		// 4. Public WebGateway -> 403
		r4 := env.withWebGateway(httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681"+ep.path, strings.NewReader(ep.body)))
		if rr := env.doMuxReq(r4); rr.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for RelayTransportWeb, got %d: %s", ep.path, rr.Code, rr.Body.String())
		}

		// 5. Unpaired mobile mTLS device -> 403
		r5 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681"+ep.path, strings.NewReader(ep.body))
		r5 = r5.WithContext(context.WithValue(r5.Context(), relayDeviceCtxKey, RelayAuthContext{
			MobileDeviceFP: strings.Repeat("f", 64),
			Transport:      RelayTransportMobileP2P,
		}))
		if rr := env.doMuxReq(r5); rr.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for unauthorized mobile device, got %d: %s", ep.path, rr.Code, rr.Body.String())
		}
	}

	// 6. mobile-accept rejects pair_uri.HostFP != expected_target_fp with 403 target_fp_mismatch.
	mismatchBody := fmt.Sprintf(`{"pair_uri":"iflyterm://fed-pair?v=1&relay=wss://relay.example/v1&node=%s&fp=%s&code=%s","expected_target_fp":%q,"target_handle":"hostb"}`,
		strings.Repeat("3", 32), strings.Repeat("4", 64), strings.Repeat("5", 32), strings.Repeat("7", 64))
	rMis := env.withMobileMTLS(httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/pair/mobile-accept", strings.NewReader(mismatchBody)))
	if rr := env.doMuxReq(rMis); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), FedErrTargetFPMismatch) {
		t.Fatalf("expected 403 %s on target fp mismatch, got %d: %s", FedErrTargetFPMismatch, rr.Code, rr.Body.String())
	}
}

// Matrix #14: Mobile dual-host_fp bridged pairing blocks third-host C hijack via TLS cert FP pinning, then succeeds for pinned host A.
func TestFedM35MobileBridgeDualFPPinningBlocksThirdHostHijack(t *testing.T) {
	relay := newInMemFedRelay(t)
	mgrA, idA, _ := newTestFedNode(t, relay, "host-a", nil)
	mgrB, idB, _ := newTestFedNode(t, relay, "host-b", nil)
	mgrC, idC, _ := newTestFedNode(t, relay, "host-c-attacker", nil)

	mobileFP := strings.Repeat("d", 64)
	relayMgrA := &RelayManager{devices: map[string]*AuthorizedDevice{mobileFP: {DeviceFP: mobileFP, DeviceID: "phone-1"}}}
	relayMgrB := &RelayManager{devices: map[string]*AuthorizedDevice{mobileFP: {DeviceFP: mobileFP, DeviceID: "phone-1"}}}

	allowMobile := func(w http.ResponseWriter, r *http.Request) bool { return true }
	muxA := http.NewServeMux()
	registerFedControlRoutes(muxA, mgrA, nil, relayMgrA, allowMobile, newFedUINonceManager(), "", true)
	if am := mgrA.ApprovalManager(); am != nil {
		t.Cleanup(am.Close)
	}
	muxB := http.NewServeMux()
	registerFedControlRoutes(muxB, mgrB, nil, relayMgrB, allowMobile, newFedUINonceManager(), "", true)
	if am := mgrB.ApprovalManager(); am != nil {
		t.Cleanup(am.Close)
	}

	withPhone := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), relayDeviceCtxKey, RelayAuthContext{
			MobileDeviceFP: mobileFP,
			MobileDeviceID: "phone-1",
			Transport:      RelayTransportMobileRelay,
		}))
	}

	// Step 1: Phone requests targeted invite on Host B pinned strictly to Host A's (node_id, host_fp).
	invBody := fmt.Sprintf(`{"expected_peer_node_id":%q,"expected_peer_fp":%q,"peer_label":"HostA-Pinned"}`, idA.NodeID, idA.SPKIFP)
	invReq := withPhone(httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/pair/mobile-invite", strings.NewReader(invBody)))
	rrInv := httptest.NewRecorder()
	muxB.ServeHTTP(rrInv, invReq)
	if rrInv.Code != http.StatusOK {
		t.Fatalf("mobile-invite on B failed: %d %s", rrInv.Code, rrInv.Body.String())
	}
	var invResp struct {
		OK          bool   `json:"ok"`
		PairURI     string `json:"pair_uri"`
		HostNodeID  string `json:"host_node_id"`
		HostFP      string `json:"host_fp"`
		ExpiresAtMs int64  `json:"expires_at_ms"`
	}
	if err := json.Unmarshal(rrInv.Body.Bytes(), &invResp); err != nil {
		t.Fatalf("decode mobile-invite response: %v", err)
	}
	if !invResp.OK || invResp.PairURI == "" || invResp.HostNodeID != idB.NodeID || invResp.HostFP != idB.SPKIFP || invResp.ExpiresAtMs <= time.Now().UnixMilli() {
		t.Fatalf("unexpected mobile-invite response: %+v", invResp)
	}

	// Red-Team Attack: Third host C steals pair_uri and attempts ALPNFedPair against Host B!
	// Host B MUST reject Fail-Closed with peer_fp_mismatch because TLS client cert FP != expected_peer_fp!
	if _, err := mgrC.AcceptHostPairing(context.Background(), invResp.PairURI, "hijack-b"); err == nil {
		t.Fatalf("SECURITY VIOLATION: third host C hijacked Host B pairing slot pinned to Host A!")
	} else if pe, ok := err.(*FedProtoError); !ok || pe.Code != FedErrPeerFPMismatch {
		t.Fatalf("expected %s rejection for host C, got: %v", FedErrPeerFPMismatch, err)
	}
	if mgrB.Store().GetAuthorizedHost(idC.SPKIFP) != nil {
		t.Fatalf("SECURITY VIOLATION: host C was persisted in Host B paired_hosts.json!")
	}

	// Step 2: Phone sends mobile-accept to legitimate Host A -> completes full ALPNFedPair handshake!
	accBody := fmt.Sprintf(`{"pair_uri":%q,"expected_target_fp":%q,"target_handle":"host-b"}`, invResp.PairURI, idB.SPKIFP)
	accReq := withPhone(httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/fed/pair/mobile-accept", strings.NewReader(accBody)))
	rrAcc := httptest.NewRecorder()
	muxA.ServeHTTP(rrAcc, accReq)
	if rrAcc.Code != http.StatusOK {
		t.Fatalf("mobile-accept on A failed: %d %s", rrAcc.Code, rrAcc.Body.String())
	}
	var accResp struct {
		OK         bool        `json:"ok"`
		PairedHost *PairedHost `json:"paired_host"`
	}
	if err := json.Unmarshal(rrAcc.Body.Bytes(), &accResp); err != nil {
		t.Fatalf("decode mobile-accept response: %v", err)
	}
	if !accResp.OK || accResp.PairedHost == nil || accResp.PairedHost.HostFP != idB.SPKIFP || accResp.PairedHost.Handle != "host-b" {
		t.Fatalf("unexpected mobile-accept response: %+v", accResp)
	}

	// Verify mutual persistence on both A and B, and C remains completely unauthorized.
	if h := mgrA.Store().GetAuthorizedHost(idB.SPKIFP); h == nil || h.Handle != "host-b" {
		t.Fatalf("expected Host B persisted on Host A, got %+v", h)
	}
	if h := mgrB.Store().GetAuthorizedHost(idA.SPKIFP); h == nil || h.NodeID != idA.NodeID {
		t.Fatalf("expected Host A persisted on Host B, got %+v", h)
	}
	if mgrB.Store().GetAuthorizedHost(idC.SPKIFP) != nil {
		t.Fatalf("host C must not be authorized on Host B")
	}
}
