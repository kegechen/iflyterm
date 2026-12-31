package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIsAttachSubcommandArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		cmdLine string
		want    bool
	}{
		{
			name: "args attach no target",
			args: []string{`C:\bin\iflyterm.exe`, "attach"},
			want: true,
		},
		{
			name: "args attach with flags and pid",
			args: []string{"wt-mirror.exe", "attach", "--sync-size", "23296"},
			want: true,
		},
		{
			name: "args short alias a",
			args: []string{"/usr/local/bin/iflyterm", "a", "12345"},
			want: true,
		},
		{
			name:    "cmdline fallback quoted path with spaces",
			cmdLine: `"C:\Program Files\iFlyTerm\iflyterm.exe" attach 23296`,
			want:    true,
		},
		{
			name: "mcp helper is not attach",
			args: []string{`C:\bin\wt-mirror.exe`, "mcp"},
			want: false,
		},
		{
			name: "web daemon is not attach",
			args: []string{`C:\bin\iflyterm.exe`, "web", "--no-auth"},
			want: false,
		},
		{
			name: "peer send mentioning attach is not attach",
			args: []string{`C:\bin\iflyterm.exe`, "peer", "send", "23296", "attach"},
			want: false,
		},
		{
			name:    "cmdline fallback run is not attach",
			cmdLine: `"C:\bin\wt-mirror.exe" run -- pwsh.exe`,
			want:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAttachSubcommandArgs(tc.args, tc.cmdLine); got != tc.want {
				t.Fatalf("isAttachSubcommandArgs(%q, %q) = %v, want %v", tc.args, tc.cmdLine, got, tc.want)
			}
		})
	}
}

func TestFilterAttachViewerSessionsWithProcs(t *testing.T) {
	sessions := []liveSession{
		// 23296: real agy session with child wt-mirror mcp (must be kept).
		{Info: SessionInfo{PID: 23296, Title: "Debug file upload"}},
		// 23352: outer wt-mirror run -> pwsh -> iflyterm attach (must be hidden).
		{Info: SessionInfo{PID: 23352, Title: "Debug file upload"}},
		// 33432: normal bare shell with no attach (must be kept).
		{Info: SessionInfo{PID: 33432, Title: "pwsh.exe"}},
		// 44000: live agent session that somehow also spawned an attach child (agent wins -> kept).
		{Info: SessionInfo{PID: 44000, Title: "Agent tab"}},
	}

	procs := map[uint32]procEntry{
		23296: {PID: 23296, PPID: 1, Name: "wt-mirror.exe"},
		19236: {PID: 19236, PPID: 23296, Name: "pwsh.exe"},
		34436: {PID: 34436, PPID: 19236, Name: "node.exe"},
		16700: {PID: 16700, PPID: 34436, Name: "agy.exe"},
		28860: {PID: 28860, PPID: 16700, Name: "wt-mirror.exe"}, // mcp child

		23352: {PID: 23352, PPID: 1, Name: "wt-mirror.exe"},
		17452: {PID: 17452, PPID: 23352, Name: "pwsh.exe"},
		28336: {PID: 28336, PPID: 17452, Name: "iflyterm.exe"}, // attach child

		33432: {PID: 33432, PPID: 1, Name: "wt-mirror.exe"},
		9764:  {PID: 9764, PPID: 33432, Name: "pwsh.exe"},

		44000: {PID: 44000, PPID: 1, Name: "wt-mirror.exe"},
		44001: {PID: 44001, PPID: 44000, Name: "pwsh.exe"},
		44002: {PID: 44002, PPID: 44001, Name: "claude.exe"},
		44003: {PID: 44003, PPID: 44001, Name: "iflyterm.exe"}, // hypothetical attach
	}

	attachPIDs := map[uint32]bool{
		28336: true,
		44003: true,
	}

	got := filterAttachViewerSessionsWithProcs(sessions, procs, func(pid uint32) bool {
		return attachPIDs[pid]
	})

	if len(got) != 3 {
		t.Fatalf("expected 3 visible sessions, got %d: %+v", len(got), got)
	}
	wantPIDs := []uint32{23296, 33432, 44000}
	for i, wp := range wantPIDs {
		if got[i].Info.PID != wp {
			t.Fatalf("got[%d].PID = %d, want %d", i, got[i].Info.PID, wp)
		}
	}
}

func TestDetectAndFilterSelfSessionForAttach(t *testing.T) {
	sessions := []liveSession{
		{Info: SessionInfo{PID: 23296}},
		{Info: SessionInfo{PID: 23352}},
	}
	t.Setenv("IFLYTERM_WT_PID", strconv.Itoa(23352))
	self := detectCurrentHostingWTPID(sessions, nil)
	if self != 23352 {
		t.Fatalf("detectCurrentHostingWTPID = %d, want 23352", self)
	}
	filtered := filterSelfSessionForAttach(sessions, self)
	if len(filtered) != 1 || filtered[0].Info.PID != 23296 {
		t.Fatalf("expected only PID 23296 after self filter, got %+v", filtered)
	}

	// Ancestor process tree fallback when IFLYTERM_WT_PID is empty (e.g. stripped env).
	t.Setenv("IFLYTERM_WT_PID", "")
	curPID := uint32(os.Getpid())
	procs := map[uint32]procEntry{
		23352:  {PID: 23352, PPID: 1, Name: "wt-mirror.exe"},
		17452:  {PID: 17452, PPID: 23352, Name: "pwsh.exe"},
		curPID: {PID: curPID, PPID: 17452, Name: "iflyterm.exe"},
	}
	if got := detectCurrentHostingWTPID(sessions, procs); got != 23352 {
		t.Fatalf("ancestor fallback detectCurrentHostingWTPID = %d, want 23352", got)
	}
	// Verify rawSessions still allows self-detection even when filterAttachViewerSessionsWithProcs hides 23352.
	afterViewerFilter := filterAttachViewerSessionsWithProcs(sessions, procs, func(pid uint32) bool {
		return pid == curPID
	})
	if len(afterViewerFilter) != 1 || afterViewerFilter[0].Info.PID != 23296 {
		t.Fatalf("expected attach viewer filter to hide 23352, got %+v", afterViewerFilter)
	}
}

func TestAttachEscapeParser(t *testing.T) {
	t.Run("raw Ctrl+] d detaches and stops trailing bytes", func(t *testing.T) {
		var p attachEscapeParser
		acts := p.Feed([]byte("abc\x1ddxyz"))
		if len(acts) != 2 {
			t.Fatalf("expected 2 actions, got %+v", acts)
		}
		if acts[0].Kind != attachActionSend || string(acts[0].Data) != "abc" {
			t.Fatalf("acts[0] = %+v, want send abc", acts[0])
		}
		if acts[1].Kind != attachActionDetach {
			t.Fatalf("acts[1] = %+v, want detach", acts[1])
		}
	})

	t.Run("split chunks for Ctrl+] r, s, literal Ctrl+], and passthrough", func(t *testing.T) {
		var p attachEscapeParser
		if acts := p.Feed([]byte{0x1d}); len(acts) != 0 {
			t.Fatalf("expected buffered escape prefix, got %+v", acts)
		}
		acts := p.Feed([]byte("r"))
		if len(acts) != 1 || acts[0].Kind != attachActionToggleReadOnly {
			t.Fatalf("expected toggle readonly, got %+v", acts)
		}
		acts = p.Feed([]byte("\x1dS"))
		if len(acts) != 1 || acts[0].Kind != attachActionToggleSyncSize {
			t.Fatalf("expected toggle sync-size, got %+v", acts)
		}
		acts = p.Feed([]byte{0x1d, 0x1d})
		if len(acts) != 1 || acts[0].Kind != attachActionSend || !bytes.Equal(acts[0].Data, []byte{0x1d}) {
			t.Fatalf("expected single literal 0x1d, got %+v", acts)
		}
		acts = p.Feed([]byte{0x1d, 'x'})
		if len(acts) != 1 || acts[0].Kind != attachActionSend || !bytes.Equal(acts[0].Data, []byte{0x1d, 'x'}) {
			t.Fatalf("expected forwarded 0x1d+'x', got %+v", acts)
		}
	})

	t.Run("bare Escape forwards immediately with zero lag and arrow CSI passes intact", func(t *testing.T) {
		var p attachEscapeParser
		acts := p.Feed([]byte{0x1b})
		if len(acts) != 1 || acts[0].Kind != attachActionSend || !bytes.Equal(acts[0].Data, []byte{0x1b}) {
			t.Fatalf("expected immediate bare Esc send, got %+v", acts)
		}
		acts = p.Feed([]byte("\x1b[A"))
		if len(acts) != 1 || acts[0].Kind != attachActionSend || string(acts[0].Data) != "\x1b[A" {
			t.Fatalf("expected arrow key CSI passthrough, got %+v", acts)
		}
	})

	t.Run("CSI-u and modifyOtherKeys Ctrl+] encodings work across chunks", func(t *testing.T) {
		for _, enc := range []string{"\x1b[93;5u", "\x1b[29;5u", "\x1b[27;5;93~"} {
			var p attachEscapeParser
			// Split sequence across two reads to verify incremental buffering.
			if acts := p.Feed([]byte(enc[:4])); len(acts) != 0 {
				t.Fatalf("enc=%q prefix should buffer, got %+v", enc, acts)
			}
			acts := p.Feed([]byte(enc[4:] + "d"))
			if len(acts) != 1 || acts[0].Kind != attachActionDetach {
				t.Fatalf("enc=%q + d expected detach, got %+v", enc, acts)
			}
		}
	})

	t.Run("edge cases: Alt+[ before Ctrl+] d, Ctrl+] before arrow CSI, and double CSI-u Ctrl+]", func(t *testing.T) {
		var p1 attachEscapeParser
		// Alt+[ arrives as "\x1b[" followed by raw Ctrl+] d: Alt+[ must flush and Ctrl+] d must still detach.
		if acts := p1.Feed([]byte("\x1b[")); len(acts) != 0 {
			t.Fatalf("expected CSI prefix buffered, got %+v", acts)
		}
		acts := p1.Feed([]byte("\x1dd"))
		if len(acts) != 2 || acts[0].Kind != attachActionSend || string(acts[0].Data) != "\x1b[" || acts[1].Kind != attachActionDetach {
			t.Fatalf("Alt+[ + Ctrl+] d got %+v", acts)
		}

		var p2 attachEscapeParser
		acts = p2.Feed([]byte("\x1d\x1b[A"))
		if len(acts) != 1 || acts[0].Kind != attachActionSend || string(acts[0].Data) != "\x1d\x1b[A" {
			t.Fatalf("Ctrl+] + arrow CSI got %+v", acts)
		}

		var p3 attachEscapeParser
		acts = p3.Feed([]byte("\x1b[93;5u\x1b[93;5u"))
		if len(acts) != 1 || acts[0].Kind != attachActionSend || !bytes.Equal(acts[0].Data, []byte{0x1d}) {
			t.Fatalf("double CSI-u Ctrl+] got %+v", acts)
		}

		var p4 attachEscapeParser
		acts = p4.Feed([]byte("\x1d\x1b[93;5u"))
		if len(acts) != 1 || acts[0].Kind != attachActionSend || !bytes.Equal(acts[0].Data, []byte{0x1d}) {
			t.Fatalf("raw + CSI-u Ctrl+] got %+v", acts)
		}
	})
}

func dialTestBrokerClient(t *testing.T, sf SessionFile, clientID string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", sf.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial broker failed: %v", err)
	}
	payload, _ := json.Marshal(authRequest{
		Token:  sf.Token,
		Client: clientID,
	})
	if err := writeFrame(conn, msgAuth, payload); err != nil {
		_ = conn.Close()
		t.Fatalf("write auth failed: %v", err)
	}
	typ, _, err := readFrame(conn)
	if err != nil || typ != msgAuthOK {
		_ = conn.Close()
		t.Fatalf("expected msgAuthOK, got typ=%d err=%v", typ, err)
	}
	return conn
}

func TestBrokerAttachDetachEndToEnd(t *testing.T) {
	t.Setenv("IFLYTERM_SESSIONS_DIR", t.TempDir())
	fpty := &fakeBrokerPTY{cols: 120, rows: 30}
	b, err := newSessionBrokerWithHeadless(fpty, "Attach Test", "pwsh.exe", t.TempDir(), 120, 30, true)
	if err != nil {
		t.Fatalf("newSessionBroker: %v", err)
	}
	defer b.Close()

	sf := SessionFile{
		PID:   b.pid,
		Addr:  b.ln.Addr().String(),
		Token: b.token,
	}

	// 1. Connect one CLI attach client and one Web viewer client.
	attachConn := dialTestBrokerClient(t, sf, "ssh-attach")
	defer attachConn.Close()
	webConn := dialTestBrokerClient(t, sf, "web-ui")
	defer webConn.Close()

	// 2. Attach client takes over terminal size (simulating `iflyterm attach --sync-size`).
	var sz [4]byte
	binary.BigEndian.PutUint16(sz[0:2], 160)
	binary.BigEndian.PutUint16(sz[2:4], 48)
	if err := writeFrame(attachConn, msgResize, sz[:]); err != nil {
		t.Fatalf("write resize: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, r := fpty.Size()
		info := b.SnapshotInfo()
		if c == 160 && r == 48 && info.AttachViewers == 1 && info.Viewers == 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if c, r := fpty.Size(); c != 160 || r != 48 {
		t.Fatalf("expected PTY resized to 160x48, got %dx%d", c, r)
	}
	if info := b.SnapshotInfo(); info.AttachViewers != 1 || info.Viewers != 2 {
		t.Fatalf("expected AttachViewers=1 Viewers=2, got %+v", info)
	}

	// 3. Invalid token on msgDetachReq must fail-closed and keep clients connected.
	badSF := sf
	badSF.Token = "wrong-token"
	if _, err := detachSessionClients(badSF, false); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("expected auth failure for bad token, got err=%v", err)
	}

	// 4. Default `iflyterm detach` disconnects ONLY ssh-attach, restores PTY size, and keeps web-ui alive.
	detached, err := detachSessionClients(sf, false)
	if err != nil {
		t.Fatalf("detachSessionClients(false): %v", err)
	}
	if detached != 1 {
		t.Fatalf("detached = %d, want 1", detached)
	}

	// attachConn must observe EOF promptly (never silently pass on read timeout).
	_ = attachConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, rerr := readFrame(attachConn); rerr != nil {
			if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
				t.Fatalf("attachConn did not close within timeout after detach: %v", rerr)
			}
			break
		}
	}

	// Host PTY size must automatically restore to 120x30 and AttachViewers drop to 0 while web-ui stays connected.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, r := fpty.Size()
		info := b.SnapshotInfo()
		if c == 120 && r == 30 && info.AttachViewers == 0 && info.Viewers == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if c, r := fpty.Size(); c != 120 || r != 30 {
		t.Fatalf("expected PTY size restored to 120x30 after detach, got %dx%d", c, r)
	}
	if info := b.SnapshotInfo(); info.AttachViewers != 0 || info.Viewers != 1 {
		t.Fatalf("expected AttachViewers=0 Viewers=1 after detach, got %+v", info)
	}

	// Broadcast must still reach the surviving web-ui client (proving underlying session stays alive).
	b.Broadcast([]byte("still-alive"))
	_ = webConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	gotAlive := false
	for {
		typ, data, rerr := readFrame(webConn)
		if rerr != nil {
			t.Fatalf("webConn closed unexpectedly while waiting for broadcast: %v", rerr)
		}
		if typ == msgOut && strings.Contains(string(data), "still-alive") {
			gotAlive = true
			break
		}
	}
	if !gotAlive {
		t.Fatalf("expected surviving web client to receive broadcast")
	}

	// 5. `allClients=true` detaches remaining web-ui viewer too.
	detachedAll, err := detachSessionClients(sf, true)
	if err != nil {
		t.Fatalf("detachSessionClients(true): %v", err)
	}
	if detachedAll != 1 {
		t.Fatalf("detachedAll = %d, want 1", detachedAll)
	}
}

func TestDetachSessionClientsOldBrokerHint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer conn.Close()
		_, _, _ = readFrame(conn)
		_ = writeFrame(conn, msgAuthErr, []byte("expected auth"))
	}()

	_, derr := detachSessionClients(SessionFile{
		PID:   99999,
		Addr:  ln.Addr().String(),
		Token: "tok",
	}, false)
	if derr == nil || !strings.Contains(derr.Error(), "旧版服务启动") || !strings.Contains(derr.Error(), "Ctrl+]") {
		t.Fatalf("expected friendly old-broker detach hint, got %v", derr)
	}
}
