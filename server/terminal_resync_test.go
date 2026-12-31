package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestVTRingBufferCrossChunkAltScreenAndClear(t *testing.T) {
	r := newVTRingBuffer(64 * 1024)
	r.Write([]byte("normal-before\r\n"))

	// OSC title containing literal "[?1049h" must NOT activate alt-screen.
	r.Write([]byte("\x1b]0;title [?1049h\x07"))
	if r.InAltScreen() {
		t.Fatalf("OSC title must not activate alt-screen")
	}

	// Enter alt-screen split across 3 chunks (`ESC`, `[?10`, `49h`).
	r.Write([]byte("prefix\x1b"))
	r.Write([]byte("[?10"))
	r.Write([]byte("49hTUI_FRAME_1"))
	if !r.InAltScreen() {
		t.Fatalf("expected InAltScreen=true after chunk-split ?1049h")
	}
	snap1 := r.Snapshot()
	if bytes.Contains(snap1, []byte("normal-before")) {
		t.Fatalf("alt-screen snapshot should start from ?1049h boundary, got %q", snap1)
	}
	if !bytes.Contains(snap1, []byte("TUI_FRAME_1")) {
		t.Fatalf("expected TUI_FRAME_1 in snapshot, got %q", snap1)
	}
	// ResyncSnapshot while in alt-screen when slice begins with ?1049h MUST emit ?1049h
	// strictly BEFORE \x1b[2J\x1b[H (and not duplicate ?1049h) so a slow consumer still on
	// the normal screen never has its normal scrollback wiped before entering alt-screen.
	resyncAlt, _ := r.ResyncSnapshot(0)
	altIdx := bytes.Index(resyncAlt, seqAltEnter1)
	clearIdx := bytes.Index(resyncAlt, resyncClearScreen)
	if altIdx < 0 || clearIdx < 0 || altIdx > clearIdx {
		t.Fatalf("ResyncSnapshot in alt-screen must place ?1049h before clear-screen: altIdx=%d clearIdx=%d raw=%q", altIdx, clearIdx, resyncAlt[:minInt(len(resyncAlt), 80)])
	}
	if bytes.Count(resyncAlt, seqAltEnter1) != 1 {
		t.Fatalf("ResyncSnapshot should emit ?1049h exactly once, got %d", bytes.Count(resyncAlt, seqAltEnter1))
	}

	// CSI 2J split across chunks while in alt-screen advances reset boundary.
	r.Write([]byte("\x1b["))
	r.Write([]byte("2J"))
	r.Write([]byte("TUI_FRAME_2"))
	snap2 := r.Snapshot()
	if bytes.Contains(snap2, []byte("TUI_FRAME_1")) {
		t.Fatalf("expected chunk-split 2J in alt-screen to advance reset boundary, got %q", snap2)
	}
	if !bytes.Contains(snap2, []byte("TUI_FRAME_2")) {
		t.Fatalf("expected TUI_FRAME_2 in snapshot, got %q", snap2)
	}

	// Exit alt-screen split across chunks: normal screen snapshot must NOT start at inner alt CSI 2J,
	// and ResyncSnapshot must explicitly emit ?1049l to pull any stale client out of alt-screen.
	r.Write([]byte("\x1b[?10"))
	r.Write([]byte("49lback-normal"))
	if r.InAltScreen() {
		t.Fatalf("expected InAltScreen=false after chunk-split ?1049l")
	}
	snapNormal := r.Snapshot()
	if !bytes.Contains(snapNormal, []byte("normal-before")) || !bytes.Contains(snapNormal, []byte("back-normal")) {
		t.Fatalf("normal snapshot after exiting alt-screen should preserve paired normal context: %q", snapNormal)
	}
	resyncNormal, _ := r.ResyncSnapshot(0)
	if !bytes.Contains(resyncNormal, seqAltExit1) {
		t.Fatalf("ResyncSnapshot outside alt-screen must emit ?1049l, got %q", resyncNormal[:minInt(len(resyncNormal), 64)])
	}
}

func TestVTRingBufferSnapshotSinceAndAlignBoundary(t *testing.T) {
	r := newVTRingBuffer(2048)
	seq1 := r.Write([]byte("line-1\r\n"))
	seq2 := r.Write([]byte("line-2-中文\r\n"))
	if seq2 <= seq1 {
		t.Fatalf("expected monotonic seq: %d <= %d", seq2, seq1)
	}

	// Exact caught-up reconnect returns empty delta and needResync=false.
	delta0, cur0, need0 := r.SnapshotSince(seq2, 0)
	if need0 || len(delta0) != 0 || cur0 != seq2 {
		t.Fatalf("expected caught-up empty delta: len=%d cur=%d need=%v", len(delta0), cur0, need0)
	}

	// In-window incremental reconnect returns exact delta bytes.
	delta1, cur1, need1 := r.SnapshotSince(seq1, 0)
	if need1 || cur1 != seq2 || string(delta1) != "line-2-中文\r\n" {
		t.Fatalf("unexpected incremental delta: got=%q cur=%d need=%v", delta1, cur1, need1)
	}

	// Overflow the 2048-byte ring buffer so seq1 slides out of window.
	r.Write([]byte("\x1b[?1049h"))
	for i := 0; i < 120; i++ {
		r.Write([]byte(fmt.Sprintf("\x1b[1;1H\x1b[38;2;12;34;56m帧数据-%03d-中文\r\n", i)))
	}
	resyncData, cur3, need3 := r.SnapshotSince(seq1, 512)
	if !need3 {
		t.Fatalf("expected needResync=true after seq1 slid out of ring")
	}
	if cur3 != r.CurrentSeq() {
		t.Fatalf("expected curSeq=%d, got %d", r.CurrentSeq(), cur3)
	}
	if !bytes.HasPrefix(resyncData, resyncResetPrefix) {
		t.Fatalf("resync payload missing safety reset prefix: %q", resyncData[:minInt(len(resyncData), 40)])
	}
	if !bytes.Contains(resyncData, resyncClearScreen) {
		t.Fatalf("resync payload missing clear-screen sequence")
	}
	if !utf8.Valid(resyncData) {
		t.Fatalf("resync payload contains invalid UTF-8")
	}

	// Verify alignTrimmedVTStart skips leading stray ST (`ESC \`) and mid-UTF-8 continuation bytes.
	stFragment := append([]byte("\x1b\\"), append([]byte{0x80, 0xBF}, []byte("安全起点")...)...)
	alignedST := alignTrimmedVTStart(stFragment)
	if string(alignedST) != "安全起点" {
		t.Fatalf("expected leading ST + UTF-8 continuation stripped, got %q", alignedST)
	}

	// Verify long mid-OSC 8 URL slice (>256B, <512B) advances to next ESC cleanly.
	longOSCFrag := append([]byte("8;;https://example.com/"+strings.Repeat("a", 300)+"\x1b\\"), []byte("\x1b[0mOK")...)
	alignedOSC := alignTrimmedVTStart(longOSCFrag)
	if !bytes.HasPrefix(alignedOSC, []byte("\x1b[0mOK")) {
		t.Fatalf("expected long mid-OSC fragment aligned to next ESC, got %q", alignedOSC[:minInt(len(alignedOSC), 32)])
	}
}

func TestBrokerAtomicSnapshotRegistrationAndSeqReconnect(t *testing.T) {
	pty := &fakeBrokerPTY{cols: 100, rows: 30}
	b := newTestBroker(t, pty)

	b.Broadcast([]byte("seed-0\r\n"))

	// Concurrently broadcast 200 sequential lines while a client authenticates.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= 200; i++ {
			b.Broadcast([]byte(fmt.Sprintf("msg-%03d\r\n", i)))
		}
	}()

	conn, err := net.DialTimeout("tcp", b.ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	authBytes, _ := json.Marshal(authRequest{Token: b.token, Client: "atomic-test", ResyncCapable: true})
	if err := writeFrame(conn, msgAuth, authBytes); err != nil {
		t.Fatalf("auth: %v", err)
	}
	ft, pay, err := readFrame(conn)
	if err != nil || ft != msgAuthOK {
		t.Fatalf("authOK: typ=%d err=%v", ft, err)
	}
	var info SessionInfo
	if err := json.Unmarshal(pay, &info); err != nil {
		t.Fatalf("unmarshal info: %v", err)
	}
	if !info.SeqCapable {
		t.Fatalf("expected SeqCapable=true in SessionInfo")
	}

	wg.Wait()
	// Note: msgPing/msgPong rides the strict high-priority ctrlSend channel and can
	// legitimately overtake queued msgOut frames on dataSend. Drain frames until the
	// client's trackedSeq catches up to the post-broadcast ring CurrentSeq().
	targetSeq := b.ring.CurrentSeq()

	var received bytes.Buffer
	trackedSeq := info.CurrentSeq
	// When info.CurrentSeq > 0, broker delivers the initial snapshot as a msgResync frame
	// immediately after msgAuthOK with seq == info.CurrentSeq; always consume that frame
	// even if all 200 broadcasts completed before client registration (info.CurrentSeq == targetSeq).
	gotInitSnap := info.CurrentSeq == 0
	for !gotInitSnap || trackedSeq < targetSeq {
		typ, data, err := readFrame(conn)
		if err != nil {
			t.Fatalf("readFrame (gotInitSnap=%v trackedSeq=%d targetSeq=%d): %v", gotInitSnap, trackedSeq, targetSeq, err)
		}
		switch typ {
		case msgOut:
			received.Write(data)
			trackedSeq += uint64(len(data))
		case msgResync:
			if len(data) < 8 {
				t.Fatalf("malformed msgResync len=%d", len(data))
			}
			// msgResync delivers a complete clean screen snapshot up to seq.
			gotInitSnap = true
			received.Reset()
			trackedSeq = binary.BigEndian.Uint64(data[:8])
			received.Write(data[8:])
		}
	}

	// Verify EVERY single message 001..200 arrived without missing a single line!
	got := received.String()
	for i := 1; i <= 200; i++ {
		needle := fmt.Sprintf("msg-%03d\r\n", i)
		if strings.Count(got, needle) != 1 {
			t.Fatalf("message %q count=%d, want 1 (atomic registration race!)", needle, strings.Count(got, needle))
		}
	}

	// Verify trackedSeq strictly matches ring.CurrentSeq() with zero drift!
	curSeq := b.ring.CurrentSeq()
	if trackedSeq != curSeq {
		t.Fatalf("wire seq invariant violated: trackedSeq=%d ring.CurrentSeq()=%d", trackedSeq, curSeq)
	}

	// Reconnect using LastSeq = currentSeq - len("msg-200\r\n") and verify exact incremental delta.
	lastLine := "msg-200\r\n"
	deltaSeq := curSeq - uint64(len(lastLine))

	conn2, err := net.DialTimeout("tcp", b.ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial2: %v", err)
	}
	defer conn2.Close()
	_ = conn2.SetDeadline(time.Now().Add(5 * time.Second))
	auth2, _ := json.Marshal(authRequest{
		Token:         b.token,
		Client:        "seq-reconnect",
		LastSeq:       deltaSeq,
		ResyncCapable: true,
	})
	if err := writeFrame(conn2, msgAuth, auth2); err != nil {
		t.Fatalf("auth2: %v", err)
	}
	ft2, pay2, err := readFrame(conn2)
	if err != nil || ft2 != msgAuthOK {
		t.Fatalf("authOK2: typ=%d err=%v", ft2, err)
	}
	var info2 SessionInfo
	_ = json.Unmarshal(pay2, &info2)
	if info2.NeedResync || info2.CurrentSeq != deltaSeq {
		t.Fatalf("expected clean incremental reconnect (needResync=false, baseSeq=%d), got needResync=%v seq=%d", deltaSeq, info2.NeedResync, info2.CurrentSeq)
	}
	ftDelta, payDelta, err := readFrame(conn2)
	if err != nil || ftDelta != msgOut || string(payDelta) != lastLine {
		t.Fatalf("expected exact incremental delta %q, got typ=%d data=%q err=%v", lastLine, ftDelta, payDelta, err)
	}
	if info2.CurrentSeq+uint64(len(payDelta)) != curSeq {
		t.Fatalf("incremental reconnect seq invariant mismatch: %d + %d != %d", info2.CurrentSeq, len(payDelta), curSeq)
	}
}

func TestBrokerSeqByteOrderInvariantAndLosslessReconnect(t *testing.T) {
	pty := &fakeBrokerPTY{cols: 120, rows: 30}
	b := newTestBroker(t, pty)

	// Helper simulating a strict seq-tracking client (matching server/web.go):
	//   msgAuthOK -> lastSeq = info.CurrentSeq
	//   msgResync -> lastSeq = bigEndianUint64(p[:8])
	//   msgOut    -> lastSeq += uint64(len(p))
	dialAndDrain := func(lastSeq uint64, afterAuth func()) (info SessionInfo, gotSeq uint64, outBytes []byte) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", b.ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		authBytes, _ := json.Marshal(authRequest{
			Token:         b.token,
			Client:        "seq-e2e-client",
			LastSeq:       lastSeq,
			ResyncCapable: true,
		})
		if err := writeFrame(conn, msgAuth, authBytes); err != nil {
			t.Fatalf("auth: %v", err)
		}
		ft, pay, err := readFrame(conn)
		if err != nil || ft != msgAuthOK {
			t.Fatalf("authOK: typ=%d err=%v", ft, err)
		}
		if err := json.Unmarshal(pay, &info); err != nil {
			t.Fatalf("unmarshal info: %v", err)
		}
		gotSeq = info.CurrentSeq
		if afterAuth != nil {
			afterAuth()
		}
		// Read until wire seq reaches the broker's CurrentSeq() (control msgPong preempts
		// dataSend by design, so ping/pong is not a data-channel barrier).
		targetSeq := b.ring.CurrentSeq()
		var buf bytes.Buffer
		for gotSeq < targetSeq || (lastSeq == 0 && targetSeq > 0 && buf.Len() == 0) {
			typ, data, err := readFrame(conn)
			if err != nil {
				t.Fatalf("readFrame (gotSeq=%d targetSeq=%d): %v", gotSeq, targetSeq, err)
			}
			switch typ {
			case msgOut:
				buf.Write(data)
				gotSeq += uint64(len(data))
			case msgResync:
				if len(data) < 8 {
					t.Fatalf("short msgResync: %d", len(data))
				}
				gotSeq = binary.BigEndian.Uint64(data[:8])
				buf.Write(data[8:])
			}
		}
		return info, gotSeq, buf.Bytes()
	}

	// 1) Empty buffer initial connect: initialSeq=0, stream multiple msgOut chunks (including UTF-8 + stripped DA query).
	info0, seq1, out1 := dialAndDrain(0, func() {
		b.Broadcast([]byte("LINE_1\r\n"))
		b.Broadcast([]byte("LINE_2_\x1b[c中文测试\r\n")) // \x1b[c stripped before ring.Write & msgOut
		b.Broadcast([]byte("\x1b[32mLINE_3_GREEN\x1b[0m\r\n"))
	})
	if info0.CurrentSeq != 0 || info0.NeedResync {
		t.Fatalf("expected empty connect seq=0 needResync=false, got seq=%d needResync=%v", info0.CurrentSeq, info0.NeedResync)
	}
	want1 := "LINE_1\r\nLINE_2_中文测试\r\n\x1b[32mLINE_3_GREEN\x1b[0m\r\n"
	if string(out1) != want1 {
		t.Fatalf("batch 1 mismatch: got %q want %q", string(out1), want1)
	}
	if seq1 != b.ring.CurrentSeq() {
		t.Fatalf("batch 1 seq drift: got %d want %d", seq1, b.ring.CurrentSeq())
	}

	// 2) Disconnect, emit 3 gap chunks, reconnect with LastSeq=seq1 -> ZERO duplicates, ZERO missed bytes.
	b.Broadcast([]byte("GAP_A\r\n"))
	b.Broadcast([]byte("GAP_B_你好世界\r\n"))
	b.Broadcast([]byte("GAP_C\r\n"))

	info2, seq2, out2 := dialAndDrain(seq1, func() {
		b.Broadcast([]byte("LIVE_AFTER_RECONNECT\r\n"))
	})
	if info2.NeedResync {
		t.Fatalf("expected lossless incremental reconnect (needResync=false), got true")
	}
	if info2.CurrentSeq != seq1 {
		t.Fatalf("incremental reconnect auth info.CurrentSeq=%d, want lastSeq=%d", info2.CurrentSeq, seq1)
	}
	want2 := "GAP_A\r\nGAP_B_你好世界\r\nGAP_C\r\nLIVE_AFTER_RECONNECT\r\n"
	if string(out2) != want2 {
		t.Fatalf("reconnect delta+live mismatch:\ngot:  %q\nwant: %q", string(out2), want2)
	}
	if seq2 != b.ring.CurrentSeq() {
		t.Fatalf("post-reconnect seq drift: got %d want %d", seq2, b.ring.CurrentSeq())
	}

	// 3) Second consecutive reconnect with LastSeq=seq2 and non-empty initial connect (LastSeq=0) on populated ring.
	b.Broadcast([]byte("GAP_D_FINAL\r\n"))
	info3, seq3, out3 := dialAndDrain(seq2, nil)
	if info3.NeedResync || string(out3) != "GAP_D_FINAL\r\n" || seq3 != b.ring.CurrentSeq() {
		t.Fatalf("2nd reconnect failed: needResync=%v out=%q seq=%d ringSeq=%d", info3.NeedResync, string(out3), seq3, b.ring.CurrentSeq())
	}

	// Fresh client connecting with LastSeq=0 to non-empty ring receives msgResync(snapSeq) with zero seq double-count!
	_, freshSeq, freshOut := dialAndDrain(0, func() {
		b.Broadcast([]byte("AFTER_FRESH_SNAP\r\n"))
	})
	if freshSeq != b.ring.CurrentSeq() {
		t.Fatalf("fresh connect on non-empty ring drifted seq: got %d want %d", freshSeq, b.ring.CurrentSeq())
	}
	if !bytes.Contains(freshOut, []byte("GAP_D_FINAL\r\n")) || !bytes.Contains(freshOut, []byte("AFTER_FRESH_SNAP\r\n")) {
		t.Fatalf("fresh connect missing expected content: %q", string(freshOut))
	}
}

func TestBrokerSlowConsumerBackpressureResyncAndControlPriority(t *testing.T) {
	pty := &fakeBrokerPTY{cols: 120, rows: 30}
	b := newTestBroker(t, pty)
	b.dataQueueCap = 4
	b.resyncMinInterval = 20 * time.Millisecond

	// Connect a ResyncCapable slow client.
	conn, err := net.DialTimeout("tcp", b.ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	authBytes, _ := json.Marshal(authRequest{
		Token:         b.token,
		Client:        "slow-resync",
		NoSnap:        true,
		MaxSnapBytes:  4096,
		ResyncCapable: true,
	})
	if err := writeFrame(conn, msgAuth, authBytes); err != nil {
		t.Fatalf("auth: %v", err)
	}
	if ft, _, err := readFrame(conn); err != nil || ft != msgAuthOK {
		t.Fatalf("authOK: typ=%d err=%v", ft, err)
	}

	// Do NOT read from conn yet — flood 400 chunks containing multi-byte UTF-8, truecolor CSI, and sync-update.
	for i := 0; i < 400; i++ {
		chunk := fmt.Sprintf("\x1b[?2026h\x1b[38;2;200;100;50m高刷帧-%04d-中文内容测试\x1b[0m\x1b[?2026l\r\n", i)
		b.Broadcast([]byte(chunk))
	}
	// Fire control frames during/after the flood — must NOT be evicted by msgOut backpressure.
	b.broadcastSizeNotify(90, 28, nil)
	b.broadcastRetryState(AutoRetryState{Status: "counting", Attempt: 1, MaxAttempts: 3, RemainingSec: 5})

	// Wait briefly for slow-consumer state to settle, then send a trailing marker and ping barrier.
	time.Sleep(40 * time.Millisecond)
	b.Broadcast([]byte("AFTER_RESYNC_TAIL_OK\r\n"))
	if err := writeFrame(conn, msgPing, []byte("barrier")); err != nil {
		t.Fatalf("ping: %v", err)
	}

	var (
		gotSizeNotify  bool
		gotRetryState  bool
		gotResync      bool
		gotTail        bool
		resyncUTF8OK   bool
		resyncHasReset bool
	)
	for {
		typ, data, err := readFrame(conn)
		if err != nil {
			t.Fatalf("readFrame: %v", err)
		}
		switch typ {
		case msgSizeNotify:
			if len(data) == 4 && binary.BigEndian.Uint16(data[0:2]) == 90 && binary.BigEndian.Uint16(data[2:4]) == 28 {
				gotSizeNotify = true
			}
		case msgRetryState:
			if bytes.Contains(data, []byte(`"counting"`)) {
				gotRetryState = true
			}
		case msgResync:
			if len(data) > 8 {
				gotResync = true
				body := data[8:]
				resyncUTF8OK = utf8.Valid(body)
				resyncHasReset = bytes.HasPrefix(body, resyncResetPrefix) && bytes.Contains(body, resyncClearScreen)
				if bytes.Contains(body, []byte("AFTER_RESYNC_TAIL_OK")) {
					gotTail = true
				}
			}
		case msgOut:
			if !utf8.Valid(data) {
				t.Fatalf("received invalid UTF-8 in msgOut frame: %q", data)
			}
			if bytes.Contains(data, []byte("AFTER_RESYNC_TAIL_OK")) {
				gotTail = true
			}
		case msgPong:
			goto done
		}
	}
done:
	if !gotSizeNotify {
		t.Fatalf("msgSizeNotify was lost during msgOut flood")
	}
	if !gotRetryState {
		t.Fatalf("msgRetryState was lost during msgOut flood")
	}
	if !gotResync || !resyncHasReset || !resyncUTF8OK {
		t.Fatalf("expected clean msgResync on backpressure: gotResync=%v hasReset=%v utf8OK=%v", gotResync, resyncHasReset, resyncUTF8OK)
	}
	if !gotTail {
		t.Fatalf("expected live tail chunk AFTER_RESYNC_TAIL_OK after resync")
	}
}

func TestSessionFileAtomicWriteAndCorruptRetry(t *testing.T) {
	sessDir := t.TempDir()
	t.Setenv("IFLYTERM_SESSIONS_DIR", sessDir)

	origDelay := sessionCorruptRetryDelay
	origAlive := sessionProcessAliveFn
	t.Cleanup(func() {
		sessionCorruptRetryDelay = origDelay
		sessionProcessAliveFn = origAlive
	})
	sessionCorruptRetryDelay = 40 * time.Millisecond

	alivePIDs := map[uint32]bool{
		11111: true,
		22222: true,
		33333: true,
		44444: false,
	}
	var aliveMu sync.Mutex
	sessionProcessAliveFn = func(pid uint32) bool {
		aliveMu.Lock()
		defer aliveMu.Unlock()
		return alivePIDs[pid]
	}

	// 1) Atomic write + load succeeds cleanly.
	sf1 := SessionFile{PID: 11111, Addr: "127.0.0.1:10001", Token: "tok1", Title: "atomic-ok", StartedAt: time.Now()}
	p1, err := writeSessionFile(sf1)
	if err != nil {
		t.Fatalf("writeSessionFile: %v", err)
	}
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("expected session file at %s: %v", p1, err)
	}

	// 2) Transient partial JSON that finishes writing within the 40ms retry window must load and NOT be deleted.
	p2 := filepath.Join(sessDir, "22222.json")
	if err := os.WriteFile(p2, []byte(`{"pid":22222`), 0600); err != nil {
		t.Fatalf("write partial p2: %v", err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		sf2 := SessionFile{PID: 22222, Addr: "127.0.0.1:10002", Token: "tok2", Title: "recovered", StartedAt: time.Now()}
		_, _ = writeSessionFile(sf2)
	}()

	// 3) Permanently corrupt JSON whose PID (33333) is ALIVE must NOT be deleted.
	p3 := filepath.Join(sessDir, "33333.json")
	if err := os.WriteFile(p3, []byte(`{corrupt`), 0600); err != nil {
		t.Fatalf("write corrupt live p3: %v", err)
	}

	// 4) Permanently corrupt JSON whose PID (44444) is DEAD SHOULD be cleaned up.
	p4 := filepath.Join(sessDir, "44444.json")
	if err := os.WriteFile(p4, []byte(`{corrupt`), 0600); err != nil {
		t.Fatalf("write corrupt dead p4: %v", err)
	}

	live := loadLiveSessionFiles()
	found := make(map[uint32]bool)
	for _, s := range live {
		found[s.PID] = true
	}
	if !found[11111] {
		t.Fatalf("expected PID 11111 loaded")
	}
	if !found[22222] {
		t.Fatalf("expected transiently partial PID 22222 recovered on retry")
	}
	if _, err := os.Stat(p3); err != nil {
		t.Fatalf("corrupt session file for ALIVE PID 33333 must NOT be deleted: %v", err)
	}
	if _, err := os.Stat(p4); !os.IsNotExist(err) {
		t.Fatalf("corrupt session file for DEAD PID 44444 should be cleaned up")
	}
}

func TestVTTextScreenWideCharEraseILAndPendingWrap(t *testing.T) {
	// 1) Delayed wrap (pendingWrap): writing exact width (20 cols) + "\r\n" must NOT insert a blank line.
	s := newVTTextScreen(20, 6)
	s.Feed([]byte("12345678901234567890\r\nSECOND"))
	lines, curRow, _ := s.SnapshotScreenLines()
	if lines[0] != "12345678901234567890" || lines[1] != "SECOND" || curRow != 1 {
		t.Fatalf("pendingWrap + CRLF inserted stray blank line: row0=%q row1=%q row2=%q curRow=%d", lines[0], lines[1], lines[2], curRow)
	}
	// Exact width followed immediately by printable char wraps cleanly onto next line.
	s2 := newVTTextScreen(20, 6)
	s2.Feed([]byte("12345678901234567890Z"))
	lines2, curRow2, _ := s2.SnapshotScreenLines()
	if lines2[0] != "12345678901234567890" || lines2[1] != "Z" || curRow2 != 1 {
		t.Fatalf("pendingWrap + printable char mismatch: row0=%q row1=%q curRow=%d", lines2[0], lines2[1], curRow2)
	}

	// 2) Wide CJK char boundary cleanup across EL, ED, ECH, DCH, ICH.
	assertNoOrphanWide := func(sc *vtTextScreen, label string) {
		t.Helper()
		for r, row := range sc.lines {
			for c, ch := range row {
				if ch == wideContinuationRune {
					if c == 0 || runeDisplayWidth(row[c-1]) != 2 {
						t.Fatalf("%s: orphaned wideContinuationRune at (%d,%d)", label, r, c)
					}
				} else if runeDisplayWidth(ch) == 2 {
					if c+1 >= sc.cols || row[c+1] != wideContinuationRune {
						t.Fatalf("%s: orphaned wide lead rune %q at (%d,%d)", label, ch, r, c)
					}
				}
			}
		}
	}

	sw := newVTTextScreen(20, 5)
	// Row 0: "中文测试" occupies cols 0..7; move to col 1 (right half of '中') and EL 0K.
	sw.Feed([]byte("中文测试\x1b[1;2H\x1b[0K"))
	assertNoOrphanWide(sw, "EL 0K mid-wide")
	wLines, _, _ := sw.SnapshotScreenLines()
	if wLines[0] != "" {
		t.Fatalf("EL 0K at col 1 should clear orphaned '中', got %q", wLines[0])
	}

	// Row 1: "中文测试"; move to col 3 (right half of '文') and DCH 1P, then col 0 DCH 3P (cross-continuation).
	sw.Feed([]byte("\x1b[2;1H中文测试\x1b[2;4H\x1b[1P"))
	assertNoOrphanWide(sw, "DCH 1P mid-wide")
	sw.Feed([]byte("\x1b[2;1H中文测试\x1b[2;1H\x1b[3P"))
	assertNoOrphanWide(sw, "DCH 3P across continuation")

	// Row 2: "中文测试"; move to col 1 (right half of '中') and ICH 1@, then col 0 (lead half) ICH 1@.
	sw.Feed([]byte("\x1b[3;1H中文测试\x1b[3;2H\x1b[1@"))
	assertNoOrphanWide(sw, "ICH 1@ mid-wide")
	sw.Feed([]byte("\x1b[3;1H中文测试\x1b[3;1H\x1b[1@"))
	assertNoOrphanWide(sw, "ICH 1@ wide lead")

	// Row 3: "中文测试"; move to col 3 (left half of '文' -> col 2..3, erase 1 cell at col 3 via ECH).
	sw.Feed([]byte("\x1b[4;1H中文测试\x1b[4;3H\x1b[1X"))
	assertNoOrphanWide(sw, "ECH 1X mid-wide")

	// 3) CSI L (Insert Lines) and CSI M (Delete Lines) within DECSTBM scroll region [2..4] (1-based).
	sl := newVTTextScreen(20, 5)
	sl.Feed([]byte("ROW0\r\nROW1\r\nROW2\r\nROW3\r\nROW4"))
	// Set scroll region rows 2..4 (0-based 1..3), move to row 2 (0-based 1), insert 1 line (CSI 1 L).
	sl.Feed([]byte("\x1b[2;4r\x1b[2;1H\x1b[1L"))
	ilLines, _, _ := sl.SnapshotScreenLines()
	if ilLines[0] != "ROW0" || ilLines[1] != "" || ilLines[2] != "ROW1" || ilLines[3] != "ROW2" || ilLines[4] != "ROW4" {
		t.Fatalf("CSI L within scroll region mismatch: %#v", ilLines)
	}
	// Delete 1 line at row 2 (CSI 1 M): ROW1 moves back up, row 3 becomes blank, ROW0/ROW4 untouched.
	sl.Feed([]byte("\x1b[2;1H\x1b[1M"))
	dlLines, _, _ := sl.SnapshotScreenLines()
	if dlLines[0] != "ROW0" || dlLines[1] != "ROW1" || dlLines[2] != "ROW2" || dlLines[3] != "" || dlLines[4] != "ROW4" {
		t.Fatalf("CSI M within scroll region mismatch: %#v", dlLines)
	}
}
