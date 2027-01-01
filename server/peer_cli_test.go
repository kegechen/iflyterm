package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFindGitWorktreeRootAndWorktreeIsolation(t *testing.T) {
	base := t.TempDir()
	mainRepo := filepath.Join(base, "repo-main")
	subDir := filepath.Join(mainRepo, "server", "sub")
	if err := os.MkdirAll(filepath.Join(mainRepo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Separate git worktree has a `.git` file pointing to common gitdir; it MUST remain a distinct root.
	wtRepo := filepath.Join(base, "repo-wt2")
	wtSub := filepath.Join(wtRepo, "android")
	if err := os.MkdirAll(wtSub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRepo, ".git"), []byte("gitdir: "+filepath.Join(mainRepo, ".git", "worktrees", "wt2")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	nonRepo := filepath.Join(base, "plain-dir")
	if err := os.MkdirAll(nonRepo, 0700); err != nil {
		t.Fatal(err)
	}

	rMain := findGitWorktreeRoot(mainRepo)
	rSub := findGitWorktreeRoot(subDir)
	rWT := findGitWorktreeRoot(wtSub)
	rPlain := findGitWorktreeRoot(nonRepo)

	if rMain == "" || rMain != rSub {
		t.Fatalf("expected nested dir to resolve to main worktree root: main=%q sub=%q", rMain, rSub)
	}
	if rWT == "" || rWT == rMain {
		t.Fatalf("separate git worktree must resolve to a distinct conflict root: main=%q wt=%q", rMain, rWT)
	}
	if rPlain != "" {
		t.Fatalf("non-git dir must return empty root, got %q", rPlain)
	}

	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(subDir)
		lower := strings.ToLower(subDir)
		if findGitWorktreeRoot(upper) != findGitWorktreeRoot(lower) {
			t.Fatalf("Windows worktree root normalization must be case-insensitive")
		}
	}
}

func TestMatchPeerTargetDisambiguationAndShortCode(t *testing.T) {
	tabs := []AgyTabSummary{
		{WTPID: 1001, HasAgy: true, ConversationID: "aaaa1111-1111-4111-8111-aaaaaaaaaaaa", RunState: "idle", Title: "A"},
		{WTPID: 1002, HasAgy: true, ConversationID: "claude:bbbb2222-2222-4222-8222-bbbbbbbbbbbb", RunState: "running", Title: "B"},
		{WTPID: 1003, HasAgy: true, ConversationID: "bbbb9999-3333-4333-8333-cccccccccccc", RunState: "idle", Title: "C"},
	}

	// Exact wt_pid
	got, _, err := matchPeerTarget(tabs, "1002")
	if err != nil || got == nil || got.WTPID != 1002 {
		t.Fatalf("expected pid 1002 match, got %+v err=%v", got, err)
	}

	// Unique 4-char short_id with optional '#'
	got, _, err = matchPeerTarget(tabs, "#aaaa")
	if err != nil || got == nil || got.WTPID != 1001 {
		t.Fatalf("expected #aaaa match, got %+v err=%v", got, err)
	}

	// Ambiguous 4-char prefix (matches provider-stripped claude:bbbb2222... and bbbb9999...)
	got, cands, err := matchPeerTarget(tabs, "bbbb")
	if err == nil || got != nil || len(cands) != 2 {
		t.Fatalf("expected ambiguity error with 2 candidates for bbbb, got target=%+v cands=%d err=%v", got, len(cands), err)
	}

	// Longer unambiguous prefix after stripping provider prefix
	got, _, err = matchPeerTarget(tabs, "bbbb22")
	if err != nil || got == nil || got.WTPID != 1002 {
		t.Fatalf("expected bbbb22 to match claude:bbbb2222..., got %+v err=%v", got, err)
	}

	// Too-short prefix rejected
	if _, _, err := matchPeerTarget(tabs, "aaa"); err == nil {
		t.Fatal("expected <4 char prefix to be rejected")
	}
}

func TestParsePeerSendArgsFlagsAndMessageProtection(t *testing.T) {
	// Message body containing "--help" or "--stdin" must NOT trigger help/flag parsing.
	opts, err := parsePeerSendArgs([]string{"aaaa", "check", "--help", "and", "--stdin"})
	if err != nil || opts.ShowHelp || opts.UseStdin || opts.AllowSelf || opts.Selector != "aaaa" || opts.Msg != "check --help and --stdin" {
		t.Fatalf("unexpected parse for body containing flags: opts=%+v err=%v", opts, err)
	}

	// Flags before selector work cleanly (including --req, --kind, --ttl, --msg-id).
	opts, err = parsePeerSendArgs([]string{"--allow-self", "--req", "REQ-AAAA-01", "--kind", "done", "--ttl", "300", "--msg-id", "msg_1", "1001", "hello"})
	if err != nil || opts.ShowHelp || opts.UseStdin || !opts.AllowSelf || opts.Selector != "1001" || opts.Msg != "hello" ||
		opts.ReqID != "REQ-AAAA-01" || opts.Kind != "done" || opts.TTLSec != 300 || opts.MsgID != "msg_1" {
		t.Fatalf("unexpected parse for envelope flags: opts=%+v err=%v", opts, err)
	}

	// --stdin works before or as sole trailing arg after selector.
	opts, err = parsePeerSendArgs([]string{"--stdin", "1001"})
	if err != nil || !opts.UseStdin || opts.Selector != "1001" {
		t.Fatalf("expected --stdin before selector to succeed, got opts=%+v err=%v", opts, err)
	}
	opts, err = parsePeerSendArgs([]string{"1001", "--stdin"})
	if err != nil || !opts.UseStdin || opts.Selector != "1001" {
		t.Fatalf("expected --stdin after selector to succeed, got opts=%+v err=%v", opts, err)
	}

	// "--" allows messages starting with "-".
	opts, err = parsePeerSendArgs([]string{"1001", "--", "--flag-like-body"})
	if err != nil || opts.Selector != "1001" || opts.Msg != "--flag-like-body" {
		t.Fatalf("expected -- separator to preserve flag-like body, got opts=%+v err=%v", opts, err)
	}

	// Top-level --help before selector shows usage.
	opts, err = parsePeerSendArgs([]string{"--help"})
	if err != nil || !opts.ShowHelp {
		t.Fatalf("expected --help to set ShowHelp=true, got opts=%+v err=%v", opts, err)
	}
}

func TestParsePeerSendArgsPostSelectorFlagsAndAliases(t *testing.T) {
	// Real-world Agent invocation: <selector> followed by --req-id / --kind / --text.
	opts, err := parsePeerSendArgs([]string{"#3e11", "--req-id", "REQ-1", "--kind", "done", "--text", "[DONE REQ-1] ok"})
	if err != nil || opts.Selector != "#3e11" || opts.ReqID != "REQ-1" || opts.Kind != "done" || opts.Msg != "[DONE REQ-1] ok" {
		t.Fatalf("unexpected parse for post-selector --req-id/--kind/--text: opts=%+v err=%v", opts, err)
	}

	// Pre-selector --req with positional body (legacy form stays 100% intact).
	opts, err = parsePeerSendArgs([]string{"--req", "REQ-1", "#3e11", "[REQ-1] hi"})
	if err != nil || opts.Selector != "#3e11" || opts.ReqID != "REQ-1" || opts.Msg != "[REQ-1] hi" {
		t.Fatalf("unexpected parse for pre-selector --req: opts=%+v err=%v", opts, err)
	}

	// "--" after <selector> stops flag parsing so "--req-id literal" is sent verbatim as message body.
	opts, err = parsePeerSendArgs([]string{"#3e11", "--", "--req-id", "literal"})
	if err != nil || opts.Selector != "#3e11" || opts.ReqID != "" || opts.Msg != "--req-id literal" {
		t.Fatalf("expected -- to pass through --req-id literal as body, got opts=%+v err=%v", opts, err)
	}

	// "--" BEFORE <selector> also disables flag parsing after <selector>.
	opts, err = parsePeerSendArgs([]string{"--", "#3e11", "--req-id", "literal"})
	if err != nil || opts.Selector != "#3e11" || opts.ReqID != "" || opts.Msg != "--req-id literal" {
		t.Fatalf("expected leading -- to keep post-selector tokens literal, got opts=%+v err=%v", opts, err)
	}

	// Post-selector flags with positional message, -m alias, and --flag=value form.
	opts, err = parsePeerSendArgs([]string{"#3e11", "--req-id=REQ-2", "--kind=ack", "--tier=read_only", "--queue-if-busy", "--allow-self", "--ttl=120", "--msg-id=m2", "-m", "[ACK REQ-2] got it"})
	if err != nil || opts.Selector != "#3e11" || opts.ReqID != "REQ-2" || opts.Kind != "ack" || opts.Tier != "read_only" ||
		!opts.QueueIfBusy || !opts.AllowSelf || opts.TTLSec != 120 || opts.MsgID != "m2" || opts.Msg != "[ACK REQ-2] got it" {
		t.Fatalf("unexpected parse for full post-selector flags & -m: opts=%+v err=%v", opts, err)
	}

	// Post-selector --stdin combined with metadata flags.
	opts, err = parsePeerSendArgs([]string{"#3e11", "--req-id", "REQ-3", "--kind", "progress", "--stdin"})
	if err != nil || !opts.UseStdin || opts.Selector != "#3e11" || opts.ReqID != "REQ-3" || opts.Kind != "progress" {
		t.Fatalf("unexpected parse for post-selector --stdin + flags: opts=%+v err=%v", opts, err)
	}

	// Post-selector -h / --help (before any positional message) shows help.
	opts, err = parsePeerSendArgs([]string{"#3e11", "--help"})
	if err != nil || !opts.ShowHelp {
		t.Fatalf("expected post-selector --help to set ShowHelp=true, got opts=%+v err=%v", opts, err)
	}

	// Mutual exclusion: --text / -m cannot be combined with positional message, --stdin, or duplicated.
	if _, err := parsePeerSendArgs([]string{"#3e11", "--text", "first", "second"}); err == nil {
		t.Fatal("expected error when combining --text with positional message")
	}
	if _, err := parsePeerSendArgs([]string{"#3e11", "-m", "first", "--stdin"}); err == nil {
		t.Fatal("expected error when combining -m with --stdin")
	}
	if _, err := parsePeerSendArgs([]string{"#3e11", "--text", "a", "-m", "b"}); err == nil {
		t.Fatal("expected error when specifying --text and -m together")
	}
	if _, err := parsePeerSendArgs([]string{"#3e11", "--text", "   "}); err == nil {
		t.Fatal("expected error for blank --text")
	}
}

func TestSanitizePeerMessageStripsControlAndEscape(t *testing.T) {
	raw := "[REQ-aaaa-01]\x00 hello\x1b[31m world\x1b]0;title\x07\n\tsecond line"
	got := sanitizePeerMessage(raw)
	if strings.ContainsRune(got, 0) || strings.ContainsRune(got, 0x1b) || strings.ContainsRune(got, 0x07) {
		t.Fatalf("control/escape bytes leaked: %q", got)
	}
	if !strings.Contains(got, "[REQ-aaaa-01] hello[31m world]0;title\n\tsecond line") {
		t.Fatalf("unexpected sanitized text: %q", got)
	}
}

func TestPeerHTTPClientSetsCLIHeaderAndSourceConvID(t *testing.T) {
	var gotAuth, gotClientHeader, gotQuery string
	var gotBody map[string]any

	const peerConv = "aaaa1111-1111-4111-8111-aaaaaaaaaaaa"
	const selfConv = "dddd4444-4444-4444-8444-dddddddddddd"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotClientHeader = r.Header.Get(peerClientHeaderKey)
		gotQuery = r.URL.RawQuery
		switch r.URL.Path {
		case "/api/agy/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tabs": []AgyTabSummary{
					{WTPID: 20001, HasAgy: true, ConversationID: peerConv, RunState: "idle", Title: "Peer"},
				},
			})
		case "/api/agy/send":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tabs, err := fetchPeerTabs(srv.URL, "secret_tok_123", true, time.Second)
	if err != nil || len(tabs) != 1 {
		t.Fatalf("fetchPeerTabs failed: tabs=%+v err=%v", tabs, err)
	}
	if gotAuth != "Bearer secret_tok_123" || gotClientHeader != "cli" || gotQuery != "tabs_only=1" {
		t.Fatalf("unexpected fetch headers/query: auth=%q client=%q query=%q", gotAuth, gotClientHeader, gotQuery)
	}

	env := &PeerEnvelope{MsgID: "msg_test_1", ReqID: "REQ-DDDD-01", Kind: "req", CreatedAtMs: time.Now().UnixMilli(), TTLSec: 900}
	sresp, err := sendPeerMessageHTTP(srv.URL, "secret_tok_123", 20001, peerConv, selfConv, "[REQ-dddd-01] hi", env, time.Second)
	if err != nil || !sresp.Delivered || sresp.Dropped {
		t.Fatalf("sendPeerMessageHTTP failed: resp=%+v err=%v", sresp, err)
	}
	if gotBody["source_conversation_id"] != selfConv || gotClientHeader != "cli" || gotBody["envelope"] == nil {
		t.Fatalf("expected source_conversation_id, envelope, and cli header, got body=%+v client=%q", gotBody, gotClientHeader)
	}
}

func TestConversationsRouteCLIGatesMobileActivityAndTabsOnly(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// CLI request (even from non-loopback IP with X-IFlyTerm-Client: cli) must NOT touch mobile activity.
	reqCLI := httptest.NewRequest(http.MethodGet, "/api/agy/conversations?tabs_only=1", nil)
	reqCLI.RemoteAddr = "100.64.0.9:51234"
	reqCLI.Header.Set(peerClientHeaderKey, peerClientHeaderVal)
	recCLI := httptest.NewRecorder()
	mux.ServeHTTP(recCLI, reqCLI)
	if recCLI.Code != http.StatusOK {
		t.Fatalf("expected 200 on tabs_only=1, got %d", recCLI.Code)
	}
	if mgr.authPrompts.HasActiveMobile() {
		t.Fatal("CLI polling /api/agy/conversations must NOT activate mobile askpass gate")
	}

	// Remote mobile request without cli header MUST touch mobile activity.
	reqMob := httptest.NewRequest(http.MethodGet, "/api/agy/conversations?tabs_only=1", nil)
	reqMob.RemoteAddr = "100.64.0.9:51235"
	recMob := httptest.NewRecorder()
	mux.ServeHTTP(recMob, reqMob)
	if recMob.Code != http.StatusOK {
		t.Fatalf("expected 200 on mobile request, got %d", recMob.Code)
	}
	if !mgr.authPrompts.HasActiveMobile() {
		t.Fatal("expected remote mobile request to activate mobile activity window")
	}
}

func TestParseHookStdinAndConvIDResolutionPrecedence(t *testing.T) {
	const agyStdinID = "aaaa1111-1111-4111-8111-aaaaaaaaaaaa"
	const agyEnvID = "eeee5555-5555-4555-8555-eeeeeeeeeeee"
	const claudeSessID = "11112222-3333-4444-5555-666677778888"

	agyRaw := []byte(`{"conversationId":"` + agyStdinID + `","invocationNum":2,"cwd":"X:\\workspace\\demo-repo","workspacePaths":["X:\\workspace"]}`)
	gotAgy := parseHookStdinBytes(agyRaw)
	if !gotAgy.ParsedJSON || gotAgy.ConvID != agyStdinID || gotAgy.InvocationNum != 2 || gotAgy.DetectedCLI != "agy" || gotAgy.WorkspacePath != `X:\workspace` {
		t.Fatalf("unexpected camelCase parse: %+v", gotAgy)
	}

	// Agy prefers stdin conversationId over env ANTIGRAVITY_CONVERSATION_ID.
	cid, cli := resolveHookConvAndCLI("agy", agyEnvID, gotAgy)
	if cid != agyStdinID || cli != "agy" {
		t.Fatalf("expected agy to prefer stdin conversationId, got cid=%q cli=%q", cid, cli)
	}

	// Claude MUST ignore inherited ANTIGRAVITY_CONVERSATION_ID.
	claudeRaw := []byte(`{"session_id":"` + claudeSessID + `","cwd":"/repo/app"}`)
	gotClaude := parseHookStdinBytes(claudeRaw)
	if !gotClaude.ParsedJSON || gotClaude.ConvID != "claude:"+claudeSessID || gotClaude.DetectedCLI != "claude" || gotClaude.Cwd != "/repo/app" {
		t.Fatalf("unexpected snake_case parse: %+v", gotClaude)
	}
	cidC, cliC := resolveHookConvAndCLI("claude", agyEnvID, gotClaude)
	if cidC != "claude:"+claudeSessID || cliC != "claude" {
		t.Fatalf("expected claude to ignore ANTIGRAVITY_CONVERSATION_ID, got cid=%q cli=%q", cidC, cliC)
	}
	cidEmpty, _ := resolveHookConvAndCLI("claude", agyEnvID, hookStdinInfo{})
	if cidEmpty != "" {
		t.Fatalf("claude with empty stdin must NOT inherit ANTIGRAVITY_CONVERSATION_ID, got %q", cidEmpty)
	}

	// Fallback regex parse must leave ParsedJSON=false so PreInvocation does not mis-fire on zero-value InvocationNum.
	truncRaw := []byte(`{"conversationId":"` + agyStdinID + `","truncated":`)
	gotTrunc := parseHookStdinBytes(truncRaw)
	if gotTrunc.ParsedJSON || gotTrunc.ConvID != agyStdinID {
		t.Fatalf("expected fallback parse ParsedJSON=false, got %+v", gotTrunc)
	}
}

func TestHookDynamicContextInjectionAndDedup(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	root := findGitWorktreeRoot(repoDir)
	now := time.Now()

	const selfConv = "dddd4444-4444-4444-8444-dddddddddddd"
	const peerConv = "cccc3333-3333-4333-8333-cccccccccccc"
	const claudeConv = "claude:11112222-3333-4444-5555-666677778888"

	// 1. SessionStart emits strict protojson injectSteps for agy, hookSpecificOutput for claude.
	t.Setenv("IFLYTERM_COLLAB_PROMPT", "")
	var agyStart bytes.Buffer
	maybeEmitHookCollabContext(&agyStart, "agy", "SessionStart", 30001, selfConv, hookStdinInfo{ParsedJSON: true})
	var agyObj map[string]any
	if err := json.Unmarshal(agyStart.Bytes(), &agyObj); err != nil {
		t.Fatalf("invalid agy SessionStart JSON: %v (%s)", err, agyStart.String())
	}
	if _, ok := agyObj["injectSteps"]; !ok || len(agyObj) != 1 {
		t.Fatalf("agy SessionStart must contain only injectSteps, got %s", agyStart.String())
	}

	var claudeStart bytes.Buffer
	maybeEmitHookCollabContext(&claudeStart, "claude", "SessionStart", 30001, claudeConv, hookStdinInfo{ParsedJSON: true})
	var claudeObj map[string]any
	if err := json.Unmarshal(claudeStart.Bytes(), &claudeObj); err != nil {
		t.Fatalf("invalid claude SessionStart JSON: %v", err)
	}
	hso, ok := claudeObj["hookSpecificOutput"].(map[string]any)
	if !ok || hso["hookEventName"] != "SessionStart" || !strings.Contains(hso["additionalContext"].(string), "iflyterm peer list") {
		t.Fatalf("unexpected claude SessionStart payload: %s", claudeStart.String())
	}

	// 2. Stop / PreToolUse / PreInvocation(invocationNum > 0) / PreInvocation(ParsedJSON=false) must emit NOTHING.
	for _, tc := range []struct {
		cli  string
		ev   string
		info hookStdinInfo
	}{
		{"agy", "Stop", hookStdinInfo{ParsedJSON: true}},
		{"agy", "PreToolUse", hookStdinInfo{ParsedJSON: true}},
		{"agy", "PreInvocation", hookStdinInfo{ParsedJSON: true, InvocationNum: 1, Cwd: repoDir}},
		{"agy", "PreInvocation", hookStdinInfo{ParsedJSON: false, InvocationNum: 0, Cwd: repoDir}},
		{"claude", "Stop", hookStdinInfo{ParsedJSON: true}},
		{"claude", "PreToolUse", hookStdinInfo{ParsedJSON: true}},
	} {
		var buf bytes.Buffer
		maybeEmitHookCollabContext(&buf, tc.cli, tc.ev, 30001, selfConv, tc.info)
		if buf.Len() != 0 {
			t.Fatalf("expected empty output for %s/%s (parsed=%v inv=%d), got %s", tc.cli, tc.ev, tc.info.ParsedJSON, tc.info.InvocationNum, buf.String())
		}
	}

	// Kill switch IFLYTERM_COLLAB_PROMPT=0 disables SessionStart injection.
	t.Setenv("IFLYTERM_COLLAB_PROMPT", "0")
	var disabledBuf bytes.Buffer
	maybeEmitHookCollabContext(&disabledBuf, "agy", "SessionStart", 30001, selfConv, hookStdinInfo{ParsedJSON: true})
	if disabledBuf.Len() != 0 {
		t.Fatalf("expected empty output when IFLYTERM_COLLAB_PROMPT=0, got %s", disabledBuf.String())
	}
	t.Setenv("IFLYTERM_COLLAB_PROMPT", "")

	// 3. Per-convID dedup: first concurrent peer notice emits, identical repeat is suppressed,
	// peer removal resets state, and re-appearing peer emits again.
	tabsWithPeer := []AgyTabSummary{
		{WTPID: 30001, HasAgy: true, ConversationID: selfConv, Cwd: repoDir, RunState: "running", Title: "Self"},
		{WTPID: 30002, HasAgy: true, ConversationID: peerConv, Cwd: repoDir, RunState: "running", Title: "Sibling"},
	}
	var b1, b2, b3, b4 bytes.Buffer
	emitWorkspacePeerNoticeIfChanged(&b1, "agy", "PreInvocation", stateDir, root, 30001, selfConv, tabsWithPeer, now)
	if !strings.Contains(b1.String(), "[iFlyTerm Workspace Notice]") || !strings.Contains(b1.String(), "30002") {
		t.Fatalf("expected workspace peer notice on first detection, got %q", b1.String())
	}

	// Same peer set -> deduplicated (empty output).
	emitWorkspacePeerNoticeIfChanged(&b2, "agy", "PreInvocation", stateDir, root, 30001, selfConv, tabsWithPeer, now.Add(time.Second))
	if b2.Len() != 0 {
		t.Fatalf("expected duplicate peer set to be suppressed, got %q", b2.String())
	}

	// Solo session -> clears dedup state, emits nothing.
	emitWorkspacePeerNoticeIfChanged(&b3, "agy", "PreInvocation", stateDir, root, 30001, selfConv, tabsWithPeer[:1], now.Add(2*time.Second))
	if b3.Len() != 0 {
		t.Fatalf("expected solo session to emit nothing, got %q", b3.String())
	}

	// Peer joins again -> re-emits notice.
	emitWorkspacePeerNoticeIfChanged(&b4, "agy", "PreInvocation", stateDir, root, 30001, selfConv, tabsWithPeer, now.Add(3*time.Second))
	if !strings.Contains(b4.String(), "[iFlyTerm Workspace Notice]") {
		t.Fatalf("expected notice to re-emit after peer rejoined, got %q", b4.String())
	}
}

func TestAuthEndpointsRespectRemoteMobileGate(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(t.Context(), mux, func(w http.ResponseWriter, r *http.Request) bool { return true }, func(uint32) string { return "" })

	// Local loopback polling /api/agy/auth/pending must NOT activate HasActiveMobile() (prevents hijacking local askpass).
	reqLocal := httptest.NewRequest(http.MethodGet, "/api/agy/auth/pending?pid=1234", nil)
	reqLocal.RemoteAddr = "127.0.0.1:54321"
	recLocal := httptest.NewRecorder()
	mux.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusOK {
		t.Fatalf("expected 200 on local auth/pending, got %d", recLocal.Code)
	}
	if mgr.authPrompts.HasActiveMobile() {
		t.Fatal("loopback request to /api/agy/auth/pending must NOT touch mobile activity")
	}

	// Remote/mobile polling /api/agy/auth/pending MUST activate HasActiveMobile().
	reqRemote := httptest.NewRequest(http.MethodGet, "/api/agy/auth/pending?pid=1234", nil)
	reqRemote.RemoteAddr = "100.64.0.12:54321"
	recRemote := httptest.NewRecorder()
	mux.ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusOK {
		t.Fatalf("expected 200 on remote auth/pending, got %d", recRemote.Code)
	}
	if !mgr.authPrompts.HasActiveMobile() {
		t.Fatal("remote request to /api/agy/auth/pending must touch mobile activity")
	}
}

func TestMergeHooksJSONNullBOMAndReadErrorSafety(t *testing.T) {
	tmp := t.TempDir()

	// 1. JSON `null` with UTF-8 BOM must not panic and must produce a valid object.
	agyPath := filepath.Join(tmp, "hooks.json")
	if err := os.WriteFile(agyPath, append([]byte{0xEF, 0xBB, 0xBF}, []byte("null\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mergeAgyHooksJSON(agyPath, "iflyterm hook notify --cli agy --event ", true); err != nil {
		t.Fatalf("mergeAgyHooksJSON failed on BOM+null: %v", err)
	}
	rawAgy, err := os.ReadFile(agyPath)
	if err != nil || !strings.Contains(string(rawAgy), `"iflyterm"`) {
		t.Fatalf("expected iflyterm entry after mergeAgyHooksJSON, err=%v raw=%q", err, string(rawAgy))
	}

	claudePath := filepath.Join(tmp, "settings.json")
	if err := os.WriteFile(claudePath, append([]byte{0xEF, 0xBB, 0xBF}, []byte("null")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mergeHooksJSON(claudePath, "iflyterm hook notify --cli claude --event ", true); err != nil {
		t.Fatalf("mergeHooksJSON failed on BOM+null: %v", err)
	}
	rawClaude, err := os.ReadFile(claudePath)
	if err != nil || !strings.Contains(string(rawClaude), `"SessionStart"`) {
		t.Fatalf("expected SessionStart hook after mergeHooksJSON, err=%v raw=%q", err, string(rawClaude))
	}

	// 2. Non-ErrNotExist read error (e.g. directory path) must fail instead of overwriting with empty map.
	dirPath := filepath.Join(tmp, "cannot-read-dir")
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := mergeAgyHooksJSON(dirPath, "iflyterm ", true); err == nil {
		t.Fatal("mergeAgyHooksJSON must return error when ReadFile fails with non-ErrNotExist")
	}
	if err := mergeHooksJSON(dirPath, "iflyterm ", true); err == nil {
		t.Fatal("mergeHooksJSON must return error when ReadFile fails with non-ErrNotExist")
	}
}

func TestResolveSelfIdentityPrefersServerTabAndPeerCLIFlags(t *testing.T) {
	const inheritedConv = "aaaa1111-1111-4111-8111-aaaaaaaaaaaa"
	const serverConv = "claude:bbbb2222-2222-4222-8222-bbbbbbbbbbbb"
	tabs := []AgyTabSummary{
		{WTPID: 1001, HasAgy: true, ConversationID: inheritedConv},
		{WTPID: 1002, HasAgy: true, ConversationID: serverConv},
		{WTPID: 1003, HasAgy: false, ConversationID: ""},
	}

	// Child Claude tab inheriting parent ANTIGRAVITY_CONVERSATION_ID must resolve to server binding.
	pid, conv := resolveSelfIdentity(tabs, 1002, inheritedConv)
	if pid != 1002 || conv != serverConv {
		t.Fatalf("expected server binding (1002, %q), got (%d, %q)", serverConv, pid, conv)
	}

	// Cleared tab must NOT fall back to stale inherited env conv ID.
	pidCleared, convCleared := resolveSelfIdentity(tabs, 1003, inheritedConv)
	if pidCleared != 1003 || convCleared != "" {
		t.Fatalf("expected cleared tab (1003, empty), got (%d, %q)", pidCleared, convCleared)
	}

	// --stdin combined with positional message args must be rejected.
	if _, err := parsePeerSendArgs([]string{"--stdin", "1001", "extra-msg"}); err == nil {
		t.Fatal("expected error when --stdin is combined with positional message args")
	}

	// Subcommand --help must work offline without a running daemon.
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for _, argv := range [][]string{
		{"list", "--help"},
		{"status", "--help"},
		{"send", "--help"},
		{"req", "--help"},
	} {
		if code := runPeerCLI(argv); code != 0 {
			t.Fatalf("expected offline %v to exit 0, got %d", argv, code)
		}
	}
}
