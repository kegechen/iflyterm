package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestBuildWebAccessURLsWildcardAndLAN(t *testing.T) {
	// 1. 0.0.0.0 with allowLAN=true expands to loopback + Tailscale + up to 3 RFC1918 LAN IPs.
	urls := buildWebAccessURLsWithEnv(webURLBuildOpts{
		Addrs:    []string{"0.0.0.0:7681"},
		Port:     7681,
		Token:    "tok123",
		NoAuth:   false,
		AllowLAN: true,
	}, "100.64.10.2", []string{"192.168.1.10", "10.0.0.5", "172.16.0.8", "192.168.2.9"})

	if len(urls) != 5 {
		t.Fatalf("expected 5 expanded urls (1 local + 1 ts + 3 lan), got %d: %+v", len(urls), urls)
	}
	if urls[0].Scope != "local" || urls[0].URL != "http://127.0.0.1:7681/?token=tok123" || !urls[0].Reachable {
		t.Fatalf("unexpected local url: %+v", urls[0])
	}
	if urls[1].Scope != "tailscale" || urls[1].URL != "http://100.64.10.2:7681/?token=tok123" {
		t.Fatalf("unexpected tailscale url: %+v", urls[1])
	}
	if urls[2].Scope != "lan" || urls[2].URL != "http://192.168.1.10:7681/?token=tok123" {
		t.Fatalf("unexpected lan url: %+v", urls[2])
	}

	// 2. --no-token strips token even when NoAuth=false.
	redacted := buildWebAccessURLsWithEnv(webURLBuildOpts{
		Addrs:        []string{"0.0.0.0:7681"},
		Port:         7681,
		Token:        "secret-token-xyz",
		NoAuth:       false,
		AllowLAN:     false,
		NoToken:      true,
		TerminalMode: true,
		PID:          4242,
	}, "", nil)
	if len(redacted) != 1 {
		t.Fatalf("expected 1 local url, got %+v", redacted)
	}
	if strings.Contains(redacted[0].URL, "secret-token-xyz") {
		t.Fatalf("redacted url must not leak token: %s", redacted[0].URL)
	}
	if redacted[0].URL != "http://127.0.0.1:7681/terminal?pid=4242" {
		t.Fatalf("unexpected terminal pid url: %s", redacted[0].URL)
	}
}

func TestBuildWebAccessURLsGatesAndIPv6(t *testing.T) {
	// 1. Explicit LAN IP without --allow-lan must be marked unreachable and never picked by --open.
	lanBlocked := buildWebAccessURLsWithEnv(webURLBuildOpts{
		Addrs:    []string{"192.168.1.50:7681"},
		Port:     7681,
		NoAuth:   true,
		AllowLAN: false,
	}, "", nil)
	if len(lanBlocked) != 1 || lanBlocked[0].Reachable {
		t.Fatalf("explicit LAN bind without --allow-lan must be unreachable: %+v", lanBlocked)
	}
	if _, ok := pickOpenableWebURL(lanBlocked); ok {
		t.Fatal("pickOpenableWebURL must not pick an unreachable 403 LAN url")
	}

	// 2. IPv6 loopback uses proper bracket formatting; IPv6 ULA is marked unreachable.
	v6 := buildWebAccessURLsWithEnv(webURLBuildOpts{
		Addrs:    []string{"[::1]:7681", "[fd7a:115c:a1e0::1]:7681"},
		Port:     7681,
		NoAuth:   true,
		AllowLAN: true,
	}, "", nil)
	if len(v6) != 2 {
		t.Fatalf("expected 2 ipv6 entries, got %+v", v6)
	}
	if v6[0].URL != "http://[::1]:7681/" || !v6[0].Reachable || v6[0].Scope != "local" {
		t.Fatalf("unexpected ipv6 loopback entry: %+v", v6[0])
	}
	if v6[1].URL != "http://[fd7a:115c:a1e0::1]:7681/" || v6[1].Reachable {
		t.Fatalf("ipv6 ULA must be marked unreachable: %+v", v6[1])
	}
	chosen, ok := pickOpenableWebURL(v6)
	if !ok || chosen.URL != "http://[::1]:7681/" {
		t.Fatalf("expected ipv6 loopback to be chosen, got %+v (%v)", chosen, ok)
	}
}

func TestValidateExternalWebURL(t *testing.T) {
	good := []string{
		"http://127.0.0.1:7681/",
		"http://127.0.0.1:7681/?pid=123&token=abcdef",
		"https://term.example.com/terminal?pid=1",
		"http://[::1]:7681/",
	}
	for _, u := range good {
		if err := validateExternalWebURL(u); err != nil {
			t.Fatalf("expected valid url %q, got err: %v", u, err)
		}
	}
	bad := []string{
		"",
		"file:///C:/Windows/win.ini",
		"javascript:alert(1)",
		"http://user:pass@127.0.0.1:7681/",
		"http://127.0.0.1:7681/a b",
		"http://127.0.0.1:7681/\"calc\"",
		`http://\evil.com/`,
		"http://127.0.0.1:7681/\ncalc",
	}
	for _, u := range bad {
		if err := validateExternalWebURL(u); err == nil {
			t.Fatalf("expected invalid url %q to be rejected", u)
		}
	}
}

func TestRunWebURLCLIArgValidation(t *testing.T) {
	if code := runWebURLCLI([]string{"--current", "--pid", "123"}); code != 2 {
		t.Fatalf("--current + --pid should exit 2, got %d", code)
	}
	if code := runWebURLCLI([]string{"--current", "--pid=123"}); code != 2 {
		t.Fatalf("--current + --pid=123 should exit 2, got %d", code)
	}
	if code := runWebURLCLI([]string{"--pid=notanumber"}); code != 2 {
		t.Fatalf("invalid --pid= should exit 2, got %d", code)
	}
	if code := runWebURLCLI([]string{"--pid", "notanumber"}); code != 2 {
		t.Fatalf("invalid --pid should exit 2, got %d", code)
	}
	if code := runWebURLCLI([]string{"--pid"}); code != 2 {
		t.Fatalf("missing --pid value should exit 2, got %d", code)
	}
	if code := runWebURLCLI([]string{"--unknown-flag"}); code != 2 {
		t.Fatalf("unknown flag should exit 2, got %d", code)
	}
}

func TestPickOpenablePriorityAndRedactedFailureHint(t *testing.T) {
	// Priority: reachable local > reachable tailscale > reachable lan
	candidates := []webAccessURL{
		{Scope: "lan", URL: "http://192.168.1.10:7681/", Reachable: true},
		{Scope: "tailscale", URL: "http://100.64.1.2:7681/", Reachable: true},
		{Scope: "local", URL: "http://127.0.0.1:7681/", Reachable: true},
	}
	chosen, ok := pickOpenableWebURL(candidates)
	if !ok || chosen.Scope != "local" {
		t.Fatalf("expected local priority, got %+v (%v)", chosen, ok)
	}

	// Without local, prefer first reachable (in listed order)
	noLocal := []webAccessURL{
		{Scope: "lan", URL: "http://192.168.1.10:7681/", Reachable: false},
		{Scope: "tailscale", URL: "http://100.64.1.2:7681/", Reachable: true},
		{Scope: "lan", URL: "http://10.0.0.5:7681/", Reachable: true},
	}
	chosen2, ok2 := pickOpenableWebURL(noLocal)
	if !ok2 || chosen2.Scope != "tailscale" {
		t.Fatalf("expected reachable tailscale, got %+v (%v)", chosen2, ok2)
	}

	// --no-token --open failure path must NEVER leak plaintext token to stderr
	secretURL := "http://127.0.0.1:7681/?token=supersecret48hex"
	hintRedacted := formatOpenBrowserFailureHint(secretURL, true, true)
	if strings.Contains(hintRedacted, "supersecret48hex") || !strings.Contains(hintRedacted, "iflyterm url") {
		t.Fatalf("redacted failure hint leaked token or missed guidance: %q", hintRedacted)
	}
	hintJSON := formatOpenBrowserFailureHint(secretURL, false, true)
	if !strings.Contains(hintJSON, secretURL) {
		t.Fatalf("non-redacted json failure hint should show url, got %q", hintJSON)
	}

	// Empty build result must be non-nil slice so JSON encodes [] instead of null
	empty := buildWebAccessURLsWithEnv(webURLBuildOpts{Addrs: []string{"   "}}, "", nil)
	if empty == nil {
		t.Fatal("expected non-nil empty slice for JSON encoding")
	}

	// Loopback-only addrs should skip Tailscale lookup
	if addrsNeedTailscaleLookup([]string{"127.0.0.1:7681", "[::1]:7681"}) {
		t.Fatal("loopback-only addrs should not trigger Tailscale lookup")
	}
	if !addrsNeedTailscaleLookup([]string{"0.0.0.0:7681"}) {
		t.Fatal("wildcard addr must trigger Tailscale lookup")
	}
}

func TestPrintWebAccessURLsRedactedGuidance(t *testing.T) {
	urls := buildWebAccessURLsWithEnv(webURLBuildOpts{
		Addrs:   []string{"127.0.0.1:7681"},
		Port:    7681,
		Token:   "super-secret-token-value-123456",
		NoAuth:  false,
		NoToken: true,
	}, "", nil)
	var buf bytes.Buffer
	printWebAccessURLs(&buf, urls, webURLPrintOpts{
		NoAuth:        false,
		RedactedToken: true,
		ShowTermHint:  true,
	})
	out := buf.String()
	if strings.Contains(out, "super-secret-token-value-123456") || strings.Contains(out, "?token=") {
		t.Fatalf("redacted startup output must never leak plaintext token: %q", out)
	}
	if !strings.Contains(out, "iflyterm url --open") || !strings.Contains(out, "iflyterm url") {
		t.Fatalf("redacted startup output should guide user to iflyterm url: %q", out)
	}
}

// W1-P1-BOOT regression: `iflyterm url` silently requests a single-use ui_ticket via local
// admin.json -> POST /api/fed/ui-session/bootstrap and appends it only to the local URL,
// falling back silently when admin.json is missing/mismatched or bootstrap fails.
func TestWebURLRequestLocalUITicketBootstrapAndAppend(t *testing.T) {
	const adminTok = "admin_super_secret_token_for_bootstrap_test_1234"
	const issuedTicket = "abcdef0123456789abcdef0123456789"

	var gotHeader string
	var gotPath string
	var statusCode = http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeader = r.Header.Get("X-IFlyTerm-Admin-Token")
		if r.Method != http.MethodPost || gotHeader != adminTok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if statusCode != http.StatusOK {
			w.WriteHeader(statusCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"ui_ticket":      issuedTicket,
			"expires_in_sec": 60,
		})
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse test server port: %v", err)
	}

	stateDir := t.TempDir()
	// 1. Missing admin.json -> silently returns "".
	if got := requestLocalUITicketBootstrap(stateDir, port, 1234, srv.Client()); got != "" {
		t.Fatalf("expected empty ticket without admin.json, got %q", got)
	}

	// 2. Valid admin.json with matching daemon PID -> fetches ui_ticket via X-IFlyTerm-Admin-Token.
	_ = os.WriteFile(filepath.Join(stateDir, "admin.json"), []byte(`{"pid":1234,"addr":"127.0.0.1:9999","token":"`+adminTok+`"}`), 0o600)
	ticket := requestLocalUITicketBootstrap(stateDir, port, 1234, srv.Client())
	if ticket != issuedTicket || gotPath != "/api/fed/ui-session/bootstrap" || gotHeader != adminTok {
		t.Fatalf("bootstrap mismatch: ticket=%q path=%q header=%q", ticket, gotPath, gotHeader)
	}

	// 3. Mismatched daemon PID -> refuses to send stale admin token and falls back silently.
	if got := requestLocalUITicketBootstrap(stateDir, port, 5678, srv.Client()); got != "" {
		t.Fatalf("expected empty ticket on PID mismatch, got %q", got)
	}

	// 4. Non-200 bootstrap response -> silent fallback.
	statusCode = http.StatusServiceUnavailable
	if got := requestLocalUITicketBootstrap(stateDir, port, 1234, srv.Client()); got != "" {
		t.Fatalf("expected empty ticket on HTTP 503, got %q", got)
	}

	// 5. attachUITicketToLocalURLs appends ?ui_ticket= or &ui_ticket= ONLY to local reachable URL.
	urls := []webAccessURL{
		{Scope: "local", URL: "http://127.0.0.1:7681/?token=tok123", Reachable: true},
		{Scope: "tailscale", URL: "http://100.64.10.2:7681/?token=tok123", Reachable: true},
		{Scope: "lan", URL: "http://192.168.1.10:7681/?token=tok123", Reachable: true},
	}
	patched := attachUITicketToLocalURLs(urls, issuedTicket)
	if !strings.Contains(patched[0].URL, "token=tok123") || !strings.Contains(patched[0].URL, "ui_ticket="+issuedTicket) {
		t.Fatalf("expected local url to include token + ui_ticket, got %q", patched[0].URL)
	}
	if strings.Contains(patched[1].URL, "ui_ticket=") || strings.Contains(patched[2].URL, "ui_ticket=") {
		t.Fatalf("non-local urls must NOT carry local ui_ticket: %+v", patched)
	}
	noQuery := appendUITicketToURL("http://127.0.0.1:7681/", issuedTicket)
	if noQuery != "http://127.0.0.1:7681/?ui_ticket="+issuedTicket {
		t.Fatalf("unexpected no-query append result: %q", noQuery)
	}
}

// W1-P1-BOOT regression: browser navigation to /?ui_ticket=... redeems HttpOnly iflyterm_ui_sid
// cookie and 302-strips ui_ticket from the URL to prevent Referer/history leakage, while
// subsequent navigation with the cookie receives <meta name="iflyterm-ui-nonce">.
func TestWebChatUITicketRedeemAnd302Strip(t *testing.T) {
	uiNonces := newFedUINonceManager()
	mux := http.NewServeMux()
	registerWebPageRoutesWithNonce(mux, func(http.ResponseWriter, *http.Request) bool { return true }, uiNonces)

	// 1. Browser navigation with Accept: text/html -> 302 strip ui_ticket (preserving pid) + Set-Cookie iflyterm_ui_sid.
	ticket := uiNonces.IssueBootstrapTicket()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/?ui_ticket="+ticket+"&pid=4242", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusFound {
		t.Fatalf("expected 302 Found to strip ui_ticket on browser navigation, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if loc != "/?pid=4242" {
		t.Fatalf("expected Location '/?pid=4242' with ui_ticket stripped, got %q", loc)
	}
	if rr.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("expected Referrer-Policy: no-referrer, got %q", rr.Header().Get("Referrer-Policy"))
	}
	var uiSid *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == fedUISessionCookieName {
			uiSid = c
		}
	}
	if uiSid == nil || !uiSid.HttpOnly || len(uiSid.Value) < 32 {
		t.Fatalf("expected HttpOnly iflyterm_ui_sid cookie, got %+v", uiSid)
	}

	// 2. Follow-up request to stripped Location with cookie -> 200 OK with injected uiNonce meta tag.
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681"+loc, nil)
	req2.Header.Set("Accept", "text/html")
	req2.AddCookie(uiSid)
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after redirect, got %d", rr2.Code)
	}
	metaRe := regexp.MustCompile(`<meta name="iflyterm-ui-nonce" content="([0-9a-f]+)">`)
	if !metaRe.MatchString(rr2.Body.String()) {
		t.Fatalf("expected <meta name=\"iflyterm-ui-nonce\"> in post-redirect HTML")
	}

	// 3. Replaying consumed ticket MUST NOT mint a new cookie or redirect.
	reqReplay := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/?ui_ticket="+ticket, nil)
	reqReplay.Header.Set("Accept", "text/html")
	rrReplay := httptest.NewRecorder()
	mux.ServeHTTP(rrReplay, reqReplay)
	if rrReplay.Code != http.StatusOK || len(rrReplay.Result().Cookies()) > 0 || metaRe.MatchString(rrReplay.Body.String()) {
		t.Fatalf("replayed ui_ticket must not redirect/mint cookie/inject nonce: code=%d cookies=%v", rrReplay.Code, rrReplay.Result().Cookies())
	}

	// 4. Non-browser programmatic request (no Accept: text/html) remains backward-compatible (200 + cookie + meta).
	ticket2 := uiNonces.IssueBootstrapTicket()
	reqCompat := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7681/chat?ui_ticket="+ticket2, nil)
	rrCompat := httptest.NewRecorder()
	mux.ServeHTTP(rrCompat, reqCompat)
	if rrCompat.Code != http.StatusOK || !metaRe.MatchString(rrCompat.Body.String()) {
		t.Fatalf("expected backward-compatible 200 + uiNonce for non-browser request, got code=%d", rrCompat.Code)
	}
}
