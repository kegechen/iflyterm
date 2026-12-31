package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kegechen/iflyterm/p2p"
	"wt-mirror/internal/relayproto"
)

func TestReadSingleLineFromReaderTTYReturnsOnNewlineWithoutEOF(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	var errBuf bytes.Buffer
	const prompt = "请粘贴中转通行证后按回车: "
	const syntheticToken = "ift1.synthetic_tty_token_value"

	done := make(chan struct{})
	var got string
	var readErr error
	go func() {
		defer close(done)
		got, readErr = readSingleLineFromReader(pr, &errBuf, true, prompt)
	}()

	// Write a single line with CRLF and intentionally keep the writer open (no EOF).
	if _, err := io.WriteString(pw, "  "+syntheticToken+"  \r\n"); err != nil {
		t.Fatalf("write to pipe failed: %v", err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("TTY readSingleLineFromReader blocked waiting for EOF instead of returning on newline")
	}

	if readErr != nil {
		t.Fatalf("expected nil error, got %v", readErr)
	}
	if got != syntheticToken {
		t.Fatalf("expected %q, got %q", syntheticToken, got)
	}
	if errBuf.String() != prompt {
		t.Fatalf("expected prompt %q on errOut, got %q", prompt, errBuf.String())
	}
}

func TestReadSingleLineFromReaderTTYEmptyLineReturnsError(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	var errBuf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := readSingleLineFromReader(pr, &errBuf, true, "请粘贴邀请码后按回车: ")
		done <- err
	}()

	if _, err := io.WriteString(pw, "   \r\n"); err != nil {
		t.Fatalf("write to pipe failed: %v", err)
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error for empty TTY line, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TTY empty line read blocked waiting for EOF")
	}

	// TTY EOF without trailing newline should still return the trimmed content.
	var eofErrBuf bytes.Buffer
	gotEOF, err := readSingleLineFromReader(strings.NewReader("  ift1.synthetic_eof_token  "), &eofErrBuf, true, "prompt: ")
	if err != nil {
		t.Fatalf("expected nil error on TTY EOF with content, got %v", err)
	}
	if gotEOF != "ift1.synthetic_eof_token" {
		t.Fatalf("expected ift1.synthetic_eof_token, got %q", gotEOF)
	}
}

func TestReadSingleLineFromReaderPipeReadsFirstNonEmptyLineAndRejectsEmpty(t *testing.T) {
	var errBuf bytes.Buffer
	got, err := readSingleLineFromReader(
		strings.NewReader("\r\n   \n  ift1.synthetic_pipe_line1  \r\nsecond_line_ignored\n"),
		&errBuf,
		false,
		"请粘贴中转通行证后按回车: ",
	)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if got != "ift1.synthetic_pipe_line1" {
		t.Fatalf("expected first non-empty line, got %q", got)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("expected no interactive prompt for non-TTY pipe, got %q", errBuf.String())
	}

	if _, err := readSingleLineFromReader(strings.NewReader(" \r\n\t\n"), &errBuf, false, "prompt: "); err == nil {
		t.Fatal("expected error on empty pipe input, got nil")
	}
}

func TestReadSingleLineFromReaderExceeds16KBReturnsError(t *testing.T) {
	// Exactly 16KB should still succeed on both TTY and non-TTY paths.
	exactTTY := strings.Repeat("a", maxStdinSecretBytes-1) + "\n"
	var errBuf bytes.Buffer
	if got, err := readSingleLineFromReader(strings.NewReader(exactTTY), &errBuf, true, "prompt: "); err != nil || len(got) != maxStdinSecretBytes-1 {
		t.Fatalf("expected 16KB TTY input to succeed, got len=%d err=%v", len(got), err)
	}
	exactPipe := strings.Repeat("b", maxStdinSecretBytes)
	if got, err := readSingleLineFromReader(strings.NewReader(exactPipe), &errBuf, false, ""); err != nil || len(got) != maxStdinSecretBytes {
		t.Fatalf("expected 16KB pipe input to succeed, got len=%d err=%v", len(got), err)
	}

	// Non-TTY exceeding 16KB must fail explicitly rather than silently truncating.
	tooLongPipe := strings.Repeat("c", maxStdinSecretBytes+1)
	if _, err := readSingleLineFromReader(strings.NewReader(tooLongPipe), &errBuf, false, ""); err == nil || !strings.Contains(err.Error(), "超过 16KB") {
		t.Fatalf("expected over-16KB error on non-TTY input, got %v", err)
	}

	// TTY exceeding 16KB must fail explicitly without waiting for EOF.
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	done := make(chan error, 1)
	go func() {
		_, err := readSingleLineFromReader(pr, &errBuf, true, "prompt: ")
		done <- err
	}()
	go func() {
		_, _ = io.WriteString(pw, strings.Repeat("d", maxStdinSecretBytes+1)+"\n")
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "超过 16KB") {
			t.Fatalf("expected over-16KB error on TTY input, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TTY over-16KB read blocked instead of returning error")
	}
}

func TestRelayLoginHelp(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		var outBuf, errBuf bytes.Buffer
		rc := runRelayLoginCLI([]string{flag}, &outBuf, &errBuf)
		if rc != 0 {
			t.Fatalf("expected exit 0 for %s, got %d (stderr=%q)", flag, rc, errBuf.String())
		}
		helpText := outBuf.String()
		for _, want := range []string{
			"iflyterm relay login",
			"Get-Clipboard | iflyterm relay login --token-stdin",
			"pbpaste | iflyterm relay login --token-stdin",
			"printf '%s\\n' '<通行证>' | iflyterm relay login --token-stdin",
		} {
			if !strings.Contains(helpText, want) {
				t.Fatalf("help output for %s missing %q:\n%s", flag, want, helpText)
			}
		}
		if errBuf.Len() != 0 {
			t.Fatalf("expected empty stderr for %s, got %q", flag, errBuf.String())
		}
	}

	var outBuf, errBuf bytes.Buffer
	if rc := runRelayLoginCLI([]string{"--help=ift1.secret_val"}, &outBuf, &errBuf); rc != 2 {
		t.Fatalf("expected exit 2 for --help=..., got %d", rc)
	}
	if strings.Contains(errBuf.String(), "ift1.secret_val") {
		t.Fatalf("stderr leaked secret value: %q", errBuf.String())
	}
}

func TestRelayLoginTokenStdinMisuseRedactsSecretAndGuidesPipe(t *testing.T) {
	const secret = "ift1.secret"
	cases := []struct {
		name string
		args []string
	}{
		{name: "positional after --token-stdin", args: []string{"--token-stdin", secret}},
		{name: "equals on --token-stdin", args: []string{"--token-stdin=" + secret}},
		{name: "positional before --token-stdin", args: []string{secret, "--token-stdin"}},
		{name: "bare passport positional", args: []string{secret}},
		{name: "--token with value", args: []string{"--token", secret}},
		{name: "--token equals value", args: []string{"--token=" + secret}},
		{name: "--relay-token with value", args: []string{"--relay-token", secret}},
		{name: "--relay-token equals value", args: []string{"--relay-token=" + secret}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			rc := runRelayLoginCLI(tc.args, &outBuf, &errBuf)
			if rc == 0 {
				t.Fatalf("expected non-zero exit code for %v, got 0", tc.args)
			}
			msg := errBuf.String()
			if strings.Contains(msg, secret) || strings.Contains(outBuf.String(), secret) {
				t.Fatalf("output MUST NOT echo plaintext secret %q:\nstdout=%s\nstderr=%s", secret, outBuf.String(), msg)
			}
			for _, want := range []string{
				"--token-stdin",
				"命令历史",
				"Get-Clipboard | iflyterm relay login --token-stdin",
				"pbpaste | iflyterm relay login --token-stdin",
			} {
				if !strings.Contains(msg, want) {
					t.Fatalf("stderr missing guidance %q for %v:\n%s", want, tc.args, msg)
				}
			}
		})
	}
}

func TestRelayLoginInviteTransferStdinAndUnknownFlagValidation(t *testing.T) {
	const inviteSecret = "INV-SYNTHETIC-SECRET-9999"
	const transferSecret = "TRF-SYNTHETIC-SECRET-8888"

	cases := []struct {
		name      string
		args      []string
		forbidden []string
		wantSub   string
	}{
		{
			name:      "invite-stdin positional",
			args:      []string{"--invite-stdin", inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "invite-stdin equals",
			args:      []string{"--invite-stdin=" + inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "transfer-stdin positional",
			args:      []string{"--transfer-stdin", transferSecret},
			forbidden: []string{transferSecret},
			wantSub:   "--transfer-stdin",
		},
		{
			name:      "transfer-stdin equals",
			args:      []string{"--transfer-stdin=" + transferSecret},
			forbidden: []string{transferSecret},
			wantSub:   "--transfer-stdin",
		},
		{
			name:    "unknown flag",
			args:    []string{"--unknown-flag"},
			wantSub: "未知参数",
		},
		{
			name:      "unknown flag with sensitive equals",
			args:      []string{"--unknown-flag=ift1.leaked_value"},
			forbidden: []string{"ift1.leaked_value"},
			wantSub:   "未知参数",
		},
		{
			name:      "short unknown flag equals redacted",
			args:      []string{"--code=ABCD-1234"},
			forbidden: []string{"ABCD-1234"},
			wantSub:   "--code=<redacted>",
		},
		{
			name:      "short single-dash flag equals redacted",
			args:      []string{"-h=ABCD-1234"},
			forbidden: []string{"ABCD-1234"},
			wantSub:   "-h=<redacted>",
		},
		{
			name:      "short positional redacted",
			args:      []string{"ABCD-1234"},
			forbidden: []string{"ABCD-1234"},
			wantSub:   "不接受位置参数",
		},
		{
			name:      "long unknown positional redacted",
			args:      []string{"synthetic_long_credential_value_12345"},
			forbidden: []string{"synthetic_long_credential_value_12345"},
			wantSub:   "不接受位置参数",
		},
		{
			name:    "missing --invite value",
			args:    []string{"--invite"},
			wantSub: "缺少参数值",
		},
		{
			name:    "empty --auth-url value",
			args:    []string{"--auth-url="},
			wantSub: "缺少参数值",
		},
		{
			name:    "conflicting credential sources",
			args:    []string{"--token-stdin", "--invite", "SYNTH-CODE"},
			wantSub: "只能指定一种凭证来源",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			rc := runRelayLoginCLI(tc.args, &outBuf, &errBuf)
			if rc != 2 {
				t.Fatalf("expected exit 2 for %v, got %d (stderr=%q)", tc.args, rc, errBuf.String())
			}
			msg := errBuf.String()
			if tc.wantSub != "" && !strings.Contains(msg, tc.wantSub) {
				t.Fatalf("expected stderr to contain %q for %v, got:\n%s", tc.wantSub, tc.args, msg)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(msg, secret) || strings.Contains(outBuf.String(), secret) {
					t.Fatalf("output leaked sensitive value %q:\nstdout=%s\nstderr=%s", secret, outBuf.String(), msg)
				}
			}
		})
	}
}

func TestParseRelayLoginArgsValidOptions(t *testing.T) {
	var errBuf bytes.Buffer
	opts, rc := parseRelayLoginArgs([]string{
		"--token-stdin",
		"--url=wss://relay.example.test/ws",
		"--auth-url", "https://auth.example.test/",
	}, &errBuf)
	if rc != 0 {
		t.Fatalf("expected rc=0, got %d (stderr=%q)", rc, errBuf.String())
	}
	if !opts.TokenStdin || opts.RelayURL != "wss://relay.example.test/ws" || opts.AuthURL != "https://auth.example.test" {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}
}

func TestRunRelayCLILoginRouting(t *testing.T) {
	if rc := runRelayCLI([]string{"login", "--unknown-flag"}); rc != 2 {
		t.Fatalf("expected runRelayCLI login --unknown-flag to exit 2, got %d", rc)
	}
	if rc := runRelayCLI([]string{"login", "--help"}); rc != 0 {
		t.Fatalf("expected runRelayCLI login --help to exit 0, got %d", rc)
	}
}

func TestParseRelayLoginArgsNilErrOutSafe(t *testing.T) {
	if _, rc := parseRelayLoginArgs([]string{"--unknown-flag"}, nil); rc != 2 {
		t.Fatalf("expected rc=2 with nil errOut, got %d", rc)
	}
	if _, rc := parseRelayPairArgs([]string{"--unknown-flag"}, nil); rc != 2 {
		t.Fatalf("expected parseRelayPairArgs rc=2 with nil errOut, got %d", rc)
	}
}

func TestParseRelayPairArgsRedactsSecrets(t *testing.T) {
	const passportSecret = "ift1.xxx_synthetic"
	const shortSecret = "ABCD-1234"

	cases := []struct {
		name      string
		args      []string
		forbidden []string
		wantSub   string
	}{
		{
			name:      "token-stdin positional",
			args:      []string{"--relay", "--token-stdin", passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "Get-Clipboard | iflyterm pair --relay --token-stdin",
		},
		{
			name:      "token-stdin equals",
			args:      []string{"--relay", "--token-stdin=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "Get-Clipboard | iflyterm pair --relay --token-stdin",
		},
		{
			name:      "invite-stdin positional",
			args:      []string{"--relay", "--invite-stdin", shortSecret},
			forbidden: []string{shortSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "invite-stdin equals",
			args:      []string{"--relay", "--invite-stdin=" + shortSecret},
			forbidden: []string{shortSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "wait equals secret",
			args:      []string{"--relay", "--wait=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "不接受等号赋值",
		},
		{
			name:      "help equals secret",
			args:      []string{"--relay", "--help=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "不接受等号赋值",
		},
		{
			name:      "relay equals secret",
			args:      []string{"--relay=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "不接受等号赋值",
		},
		{
			name:      "json equals secret",
			args:      []string{"--relay", "--json=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "不接受等号赋值",
		},
		{
			name:      "prompt-token equals secret",
			args:      []string{"--relay", "--prompt-token=" + passportSecret},
			forbidden: []string{passportSecret},
			wantSub:   "不接受等号赋值",
		},
		{
			name:      "nextVal following flag equals redacted",
			args:      []string{"--relay", "--invite", "--code=" + shortSecret},
			forbidden: []string{shortSecret},
			wantSub:   "--code=<redacted>",
		},
		{
			name:      "bare short positional rejected without echo",
			args:      []string{"--relay", shortSecret},
			forbidden: []string{shortSecret},
			wantSub:   "pair --relay 不接受位置参数",
		},
		{
			name:      "unknown flag equals redacted",
			args:      []string{"--relay", "--code=" + shortSecret},
			forbidden: []string{shortSecret},
			wantSub:   "--code=<redacted>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errBuf bytes.Buffer
			_, rc := parseRelayPairArgs(tc.args, &errBuf)
			if rc == 0 {
				t.Fatalf("expected non-zero exit code for %v, got 0", tc.args)
			}
			msg := errBuf.String()
			if tc.wantSub != "" && !strings.Contains(msg, tc.wantSub) {
				t.Fatalf("expected stderr to contain %q for %v, got:\n%s", tc.wantSub, tc.args, msg)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(msg, secret) {
					t.Fatalf("stderr leaked secret %q for %v:\n%s", secret, tc.args, msg)
				}
			}
		})
	}
}

func TestWriteRelayStatusOutputP2P(t *testing.T) {
	t.Run("human_auto_with_active_p2p_nat_and_stun", func(t *testing.T) {
		var buf bytes.Buffer
		writeRelayStatusOutput(&buf, RelayStatusSnapshot{
			Enabled:           true,
			Connected:         true,
			RelayURL:          "wss://relay.example.test/v1",
			NodeID:            "node-test-01",
			PCFP:              strings.Repeat("a", 64),
			ActiveSessions:    1,
			ActiveP2PSessions: 2,
			P2PMode:           string(p2p.ModeAuto),
			P2PNATType:        p2p.NATCone,
			P2PSTUNServer:     "stun.cloudflare.com:3478",
			DevicesCount:      3,
		}, false)
		out := buf.String()
		for _, want := range []string{
			"直连加速   : 自动直连 (auto)",
			"活跃直连   : 2 台设备",
			"NAT 类型   : 圆锥 NAT (cone)",
			"STUN 节点  : stun.cloudflare.com:3478",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected human status output to contain %q, got:\n%s", want, out)
			}
		}
	})

	t.Run("human_lan_only_and_symmetric_nat", func(t *testing.T) {
		var buf bytes.Buffer
		writeRelayStatusOutput(&buf, RelayStatusSnapshot{
			Enabled:           true,
			Connected:         true,
			ActiveP2PSessions: 1,
			P2PMode:           string(p2p.ModeLANOnly),
			P2PNATType:        p2p.NATSymmetric,
		}, false)
		out := buf.String()
		for _, want := range []string{
			"直连加速   : 仅局域网 (lan_only)",
			"活跃直连   : 1 台设备",
			"NAT 类型   : 对称 NAT (symmetric)",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected human status output to contain %q, got:\n%s", want, out)
			}
		}
		if strings.Contains(out, "STUN 节点") {
			t.Fatalf("did not expect STUN node line when P2PSTUNServer is empty:\n%s", out)
		}
	})

	t.Run("human_off_omits_p2p_runtime_lines", func(t *testing.T) {
		var buf bytes.Buffer
		writeRelayStatusOutput(&buf, RelayStatusSnapshot{
			Enabled:   true,
			Connected: true,
			P2PMode:   string(p2p.ModeOff),
		}, false)
		out := buf.String()
		if !strings.Contains(out, "直连加速   : 已关闭 (off)") {
			t.Fatalf("expected off label, got:\n%s", out)
		}
		for _, unwanted := range []string{"活跃直连", "NAT 类型", "STUN 节点"} {
			if strings.Contains(out, unwanted) {
				t.Fatalf("did not expect %q when P2P is off and idle:\n%s", unwanted, out)
			}
		}
	})

	t.Run("json_output_and_omitempty_compatibility", func(t *testing.T) {
		var buf bytes.Buffer
		writeRelayStatusOutput(&buf, RelayStatusSnapshot{
			Enabled:           true,
			Connected:         true,
			RelayURL:          "wss://relay.example.test/v1",
			ActiveSessions:    1,
			ActiveP2PSessions: 2,
			P2PMode:           string(p2p.ModeAuto),
			P2PNATType:        p2p.NATCone,
			P2PSTUNServer:     "stun.chat.bilibili.com:3478",
			DevicesCount:      2,
		}, true)
		var decoded map[string]any
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("unmarshal status JSON: %v\n%s", err, buf.String())
		}
		if decoded["p2p_mode"] != "auto" || decoded["p2p_nat_type"] != "cone" ||
			decoded["p2p_stun_server"] != "stun.chat.bilibili.com:3478" || decoded["active_p2p_sessions"] != float64(2) {
			t.Fatalf("unexpected JSON P2P fields: %+v", decoded)
		}

		// Empty optional fields must be omitted for backwards compatibility.
		buf.Reset()
		writeRelayStatusOutput(&buf, RelayStatusSnapshot{
			Enabled:   false,
			Connected: false,
			P2PMode:   string(p2p.ModeOff),
		}, true)
		var minDecoded map[string]any
		if err := json.Unmarshal(buf.Bytes(), &minDecoded); err != nil {
			t.Fatalf("unmarshal minimal JSON: %v", err)
		}
		for _, key := range []string{"active_p2p_sessions", "p2p_nat_type", "p2p_stun_server"} {
			if _, exists := minDecoded[key]; exists {
				t.Fatalf("expected optional key %q to be omitted when empty, got %+v", key, minDecoded)
			}
		}
	})

	t.Run("env_p2p_mode_fallback", func(t *testing.T) {
		t.Setenv("IFLYTERM_P2P_MODE", "")
		if got := configuredP2PModeFromEnv(); got != p2p.ModeAuto {
			t.Fatalf("empty env expected auto, got %q", got)
		}
		t.Setenv("IFLYTERM_P2P_MODE", "lan_only")
		if got := configuredP2PModeFromEnv(); got != p2p.ModeLANOnly {
			t.Fatalf("lan_only env expected lan_only, got %q", got)
		}
		t.Setenv("IFLYTERM_P2P_MODE", "OFF")
		if got := configuredP2PModeFromEnv(); got != p2p.ModeOff {
			t.Fatalf("OFF env expected off, got %q", got)
		}
		t.Setenv("IFLYTERM_P2P_MODE", "invalid")
		if got := configuredP2PModeFromEnv(); got != p2p.ModeAuto {
			t.Fatalf("invalid env expected auto fallback, got %q", got)
		}
	})
}

func TestRelayManagerStatusRecordsSTUNServerAndNATType(t *testing.T) {
	mgr, _ := newTestP2PRelayManager(t)
	_, dev := addTestAuthorizedDevice(t, mgr, "status_stun_dev")
	_, relayHandler, _ := newTestRelayHTTPStack(t, mgr)
	mgr.p2pCooldown = 0
	mgr.p2pPunchTimeout = 400 * time.Millisecond
	mgr.p2pBindIP = "127.0.0.1"
	mgr.p2pLocalCandsFn = func(port int) []p2p.Candidate {
		return []p2p.Candidate{{Type: p2p.CandidateLAN, IP: "192.168.70.10", Port: port, Prio: 190}}
	}

	stun1 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
		return &net.UDPAddr{IP: net.ParseIP("203.0.113.20").To4(), Port: from.Port}
	})
	stun2 := startMockSTUNServer(t, func(from *net.UDPAddr) *net.UDPAddr {
		return &net.UDPAddr{IP: net.ParseIP("203.0.113.20").To4(), Port: from.Port}
	})
	mgr.p2pSTUNServersOverride = []string{stun1.addr, stun2.addr}
	mgr.p2pSTUNOpts = &p2p.STUNRaceOptions{
		Deadline:          1500 * time.Millisecond,
		Grace:             150 * time.Millisecond,
		AllowLocalForTest: true,
	}

	negReq := makeTestNegotiateReq(t, "192.168.70.20", 54000)
	negReq.Mode = p2p.ModeAuto
	body, _ := json.Marshal(negReq)
	req := httptest.NewRequest(http.MethodPost, "http://"+p2p.SignalHost+p2p.SignalPath, bytes.NewReader(body))
	req.Host = p2p.SignalHost
	req = withRelayCtx(req, RelayAuthContext{
		MobileDeviceID: dev.DeviceID,
		MobileDeviceFP: dev.DeviceFP,
		Transport:      RelayTransportMobileRelay,
	})
	rec := httptest.NewRecorder()
	relayHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", rec.Code, rec.Body.String())
	}

	snap := mgr.Status()
	if snap.P2PMode != string(p2p.ModeAuto) || snap.P2PNATType != p2p.NATCone {
		t.Fatalf("unexpected P2P status snapshot: %+v", snap)
	}
	if snap.P2PSTUNServer != stun1.addr && snap.P2PSTUNServer != stun2.addr {
		t.Fatalf("expected P2PSTUNServer to be one of mock STUN servers (%s or %s), got %q", stun1.addr, stun2.addr, snap.P2PSTUNServer)
	}

	// When P2PMode is off, Status() must suppress cached NATType and STUNServer.
	t.Setenv("IFLYTERM_P2P_MODE", "off")
	offSnap := mgr.Status()
	if offSnap.P2PMode != string(p2p.ModeOff) || offSnap.P2PNATType != "" || offSnap.P2PSTUNServer != "" {
		t.Fatalf("expected empty P2PNATType/P2PSTUNServer when mode=off, got %+v", offSnap)
	}
	t.Setenv("IFLYTERM_P2P_MODE", "auto")

	// closeAllActiveSessions() must clear cached NATType and STUNServer under authMu.
	mgr.closeAllActiveSessions()
	clearedSnap := mgr.Status()
	if clearedSnap.P2PNATType != "" || clearedSnap.P2PSTUNServer != "" {
		t.Fatalf("expected closeAllActiveSessions to clear P2PNATType/P2PSTUNServer, got %+v", clearedSnap)
	}
}

func TestRelayRefreshHelpAndArgValidation(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLI([]string{flag}, &outBuf, &errBuf)
		if rc != 0 {
			t.Fatalf("expected exit 0 for %s, got %d (stderr=%q)", flag, rc, errBuf.String())
		}
		if !strings.Contains(outBuf.String(), "iflyterm relay refresh") || !strings.Contains(outBuf.String(), "--invite-stdin") {
			t.Fatalf("unexpected help output:\n%s", outBuf.String())
		}
	}

	const inviteSecret = "IFT-SYNTH-SECRET-9999"
	cases := []struct {
		name      string
		args      []string
		forbidden []string
		wantSub   string
	}{
		{
			name:      "invite-stdin positional",
			args:      []string{"--invite-stdin", inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "invite-stdin equals",
			args:      []string{"--invite-stdin=" + inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "--invite-stdin",
		},
		{
			name:      "mutually exclusive invite flags",
			args:      []string{"--invite", inviteSecret, "--invite-stdin"},
			forbidden: []string{inviteSecret},
			wantSub:   "互斥",
		},
		{
			name:      "unknown flag redacts secret",
			args:      []string{"--code=" + inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "未知参数",
		},
		{
			name:    "missing --invite value",
			args:    []string{"--invite"},
			wantSub: "缺少参数值",
		},
		{
			name:    "empty --invite equals value",
			args:    []string{"--invite="},
			wantSub: "缺少参数值",
		},
		{
			name:      "dash prefixed invite code redacted",
			args:      []string{"-" + inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "未知参数",
		},
		{
			name:      "positional invite rejected",
			args:      []string{inviteSecret},
			forbidden: []string{inviteSecret},
			wantSub:   "不接受位置参数",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			rc := runRelayRefreshCLI(tc.args, &outBuf, &errBuf)
			if rc != 2 {
				t.Fatalf("expected exit 2 for %v, got %d (stderr=%q)", tc.args, rc, errBuf.String())
			}
			msg := errBuf.String()
			if !strings.Contains(msg, tc.wantSub) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", tc.wantSub, msg)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(msg, secret) || strings.Contains(outBuf.String(), secret) {
					t.Fatalf("output leaked secret %q:\nstdout=%s\nstderr=%s", secret, outBuf.String(), msg)
				}
			}
		})
	}
}

func TestRelayRefreshInviteInPlaceVIPUpgrade(t *testing.T) {
	t.Setenv("IFLYTERM_STATE_DIR", t.TempDir())
	t.Setenv("IFLYTERM_DATA_DIR", t.TempDir())

	issuerSeed := bytes.Repeat([]byte{0x61}, ed25519.SeedSize)
	issuerPriv := ed25519.NewKeyFromSeed(issuerSeed)
	now := time.Now().Truncate(time.Second)

	freePassport, _, err := relayproto.IssuePassport(issuerPriv, relayproto.PassportPayload{
		V:        1,
		Kid:      "k1",
		JTI:      "aaaaaaaaaaaaaaaa",
		Sub:      "gh:987654",
		Tier:     relayproto.TierFree,
		Scope:    relayproto.ScopeFull,
		MaxHosts: 3,
		IAT:      now.Add(-24 * time.Hour).Unix(),
		EXP:      now.Add(89 * 24 * time.Hour).Unix(),
	}, nil)
	if err != nil {
		t.Fatalf("IssuePassport free failed: %v", err)
	}

	// 故意使用短时长 30 天 VIP 体验码（EXP < 原 89 天 Free EXP），验证客户端允许合法缩短且以验签后 newFP.Payload 为准
	vipExp := now.Add(30 * 24 * time.Hour).Unix()
	vipPassport, _, err := relayproto.IssuePassport(issuerPriv, relayproto.PassportPayload{
		V:        1,
		Kid:      "k1",
		JTI:      "bbbbbbbbbbbbbbbb",
		Sub:      "gh:987654",
		Tier:     relayproto.TierVIP,
		Scope:    relayproto.ScopeFull,
		MaxHosts: 0,
		IAT:      now.Unix(),
		EXP:      vipExp,
	}, nil)
	if err != nil {
		t.Fatalf("IssuePassport vip failed: %v", err)
	}

	var gotCode string
	var inviteCalls int
	var refreshCalls int
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		pc, perr := relayproto.ParsePassportCertHeader(r.Header.Get(relayproto.HeaderCert))
		if perr != nil || pc.Payload.Sub != "gh:987654" {
			http.Error(w, `{"code":"invalid_cert"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/auth/invite/renew":
			inviteCalls++
			var req struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(raw, &req)
			gotCode = req.Code
			switch req.Code {
			case "IFT-FAIL-4030-0000-0000":
				http.Error(w, `{"code":"vip_invite_required","error":"需要 VIP 邀请码"}`, http.StatusForbidden)
				return
			case "IFT-BAD-SUB0-0000-0000":
				wrongSub, _, _ := relayproto.IssuePassport(issuerPriv, relayproto.PassportPayload{
					V: 1, Kid: "k1", JTI: "cccccccccccccccc", Sub: "inv:deadbeef12345678",
					Tier: relayproto.TierVIP, Scope: relayproto.ScopeFull, MaxHosts: 0,
					IAT: now.Unix(), EXP: vipExp,
				}, nil)
				_ = json.NewEncoder(w).Encode(PassportIssueResp{Passport: wrongSub, Sub: "gh:987654", Tier: relayproto.TierVIP, EXP: vipExp})
				return
			case "IFT-BAD-PAIR-0000-0000":
				pairOnly, _, _ := relayproto.IssuePassport(issuerPriv, relayproto.PassportPayload{
					V: 1, Kid: "k1", JTI: "dddddddddddddddd", Sub: "gh:987654",
					Tier: relayproto.TierVIP, Scope: relayproto.ScopePairOnly, BindNode: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					MaxHosts: 0, IAT: now.Unix(), EXP: now.Add(5 * time.Minute).Unix(),
				}, nil)
				_ = json.NewEncoder(w).Encode(PassportIssueResp{Passport: pairOnly, Sub: "gh:987654", Tier: relayproto.TierVIP, EXP: vipExp})
				return
			}
			// 外层 JSON 故意伪造不一致字段，验证客户端只信 newFP.Payload
			_ = json.NewEncoder(w).Encode(PassportIssueResp{
				Passport: vipPassport,
				Sub:      "spoofed:sub",
				Tier:     relayproto.TierFree,
				Scope:    relayproto.ScopeFull,
				MaxHosts: 3,
				IAT:      now.Unix(),
				EXP:      now.Add(1 * time.Hour).Unix(),
				JTI:      "bbbbbbbbbbbbbbbb",
			})
		case "/v1/auth/refresh":
			refreshCalls++
			_ = json.NewEncoder(w).Encode(PassportIssueResp{
				Passport: vipPassport,
				Sub:      "gh:987654",
				Tier:     relayproto.TierVIP,
				Scope:    relayproto.ScopeFull,
				MaxHosts: 0,
				IAT:      now.Unix(),
				EXP:      vipExp,
				JTI:      "bbbbbbbbbbbbbbbb",
			})
		default:
			http.Error(w, `{"code":"not_found"}`, http.StatusNotFound)
		}
	}))
	defer authSrv.Close()

	// 1) 未登录状态下 --invite-stdin 直接报错，不触碰 stdin
	{
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLIWithIO([]string{"--invite-stdin"}, strings.NewReader("IFT-SHOULD-NOT-READ\n"), false, &outBuf, &errBuf)
		if rc != 1 || !strings.Contains(errBuf.String(), "未登录") {
			t.Fatalf("expected unauthenticated failure before stdin read, got rc=%d stderr=%q", rc, errBuf.String())
		}
	}

	// 2) 非官方 relay_url 预检拦截，绝不调用 auth 消费一次性邀请码
	if err := saveRelayConfig(RelayConfig{
		Enabled:    true,
		RelayURL:   "wss://selfhosted.example.com:18445/v1",
		RelayToken: freePassport,
		AuthURL:    authSrv.URL,
	}); err != nil {
		t.Fatalf("saveRelayConfig non-official failed: %v", err)
	}
	{
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLIWithIO([]string{"--invite=IFT-TEST-VIP1-2345-6789"}, nil, false, &outBuf, &errBuf)
		if rc != 1 || inviteCalls != 0 || !strings.Contains(errBuf.String(), "邀请码未被消费") {
			t.Fatalf("expected precheck block without calling auth, rc=%d inviteCalls=%d stderr=%q", rc, inviteCalls, errBuf.String())
		}
	}

	// 3) 写入合法官方配置，验证失败响应/错 sub/pair_only 均拒收且不覆盖原配置
	if err := saveRelayConfig(RelayConfig{
		Enabled:    true,
		RelayURL:   "wss://relay-term.ifly.qzz.io:18445/v1",
		RelayToken: freePassport,
		AuthURL:    authSrv.URL,
	}); err != nil {
		t.Fatalf("saveRelayConfig failed: %v", err)
	}
	for _, badCode := range []string{"IFT-FAIL-4030-0000-0000", "IFT-BAD-SUB0-0000-0000", "IFT-BAD-PAIR-0000-0000"} {
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLIWithIO([]string{"--invite=" + badCode}, nil, false, &outBuf, &errBuf)
		if rc != 1 {
			t.Fatalf("expected rc=1 for %s, got %d", badCode, rc)
		}
		if strings.Contains(outBuf.String(), "[OK]") || strings.Contains(errBuf.String(), badCode) {
			t.Fatalf("unexpected [OK] or secret leak for %s: stdout=%q stderr=%q", badCode, outBuf.String(), errBuf.String())
		}
		cur, _ := loadRelayConfig()
		if cur.RelayToken != freePassport {
			t.Fatalf("expected RelayToken unchanged after rejected response for %s", badCode)
		}
	}

	// 4) 通过 --invite-stdin 管道成功原地升级短时长 VIP，输出取自 newFP.Payload 并落盘
	{
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLIWithIO([]string{"--invite-stdin"}, strings.NewReader("  IFT-TEST-VIP1-2345-6789  \n"), false, &outBuf, &errBuf)
		if rc != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", rc, errBuf.String())
		}
		if gotCode != "IFT-TEST-VIP1-2345-6789" {
			t.Fatalf("expected invite code sent to /v1/auth/invite/renew, got %q", gotCode)
		}
		out := outBuf.String()
		if !strings.Contains(out, "已原地升级为 VIP") || !strings.Contains(out, "gh:987654") || strings.Contains(out, "spoofed:sub") {
			t.Fatalf("expected VIP in-place upgrade message derived from newFP.Payload, got:\n%s", out)
		}
		saved, err := loadRelayConfig()
		if err != nil || saved.RelayToken != vipPassport {
			t.Fatalf("expected saved RelayToken updated to VIP passport, err=%v", err)
		}
	}

	// 5) 重置回 Free 证，测试无参 iflyterm relay refresh 同步 VIP 成功
	if err := saveRelayConfig(RelayConfig{
		Enabled:    true,
		RelayURL:   "wss://relay-term.ifly.qzz.io:18445/v1",
		RelayToken: freePassport,
		AuthURL:    authSrv.URL,
	}); err != nil {
		t.Fatalf("saveRelayConfig reset failed: %v", err)
	}
	{
		var outBuf, errBuf bytes.Buffer
		rc := runRelayRefreshCLIWithIO(nil, nil, false, &outBuf, &errBuf)
		if rc != 0 || refreshCalls == 0 {
			t.Fatalf("expected bare refresh success, rc=%d calls=%d stderr=%q", rc, refreshCalls, errBuf.String())
		}
		if !strings.Contains(outBuf.String(), "已原地升级为 VIP") {
			t.Fatalf("expected VIP upgrade prompt on bare refresh, got:\n%s", outBuf.String())
		}
		saved, _ := loadRelayConfig()
		if saved.RelayToken != vipPassport {
			t.Fatalf("expected saved RelayToken updated to VIP passport on bare refresh")
		}
	}
}
