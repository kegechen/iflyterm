package main

import (
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

const (
	minTerminalCols = 20
	maxTerminalCols = 500
	minTerminalRows = 5
	maxTerminalRows = 200

	defaultBrokerDataQueueCap  = 256
	defaultBrokerCtrlQueueCap  = 64
	defaultBrokerResyncMinWait = 250 * time.Millisecond
)

func clampTerminalSize(cols, rows int) (int, int) {
	if cols < minTerminalCols {
		cols = minTerminalCols
	} else if cols > maxTerminalCols {
		cols = maxTerminalCols
	}
	if rows < minTerminalRows {
		rows = minTerminalRows
	} else if rows > maxTerminalRows {
		rows = maxTerminalRows
	}
	return cols, rows
}

func clampTerminalSizeU16(cols, rows uint16) (uint16, uint16) {
	c, r := clampTerminalSize(int(cols), int(rows))
	return uint16(c), uint16(r)
}

type brokerFrame struct {
	typ     byte
	data    []byte
	seq     uint64
	flushed chan struct{}
}

type remoteClient struct {
	conn          net.Conn
	ctrlSend      chan brokerFrame
	dataSend      chan brokerFrame
	resyncWake    chan struct{}
	readonly      bool
	clientID      string
	maxSnapBytes  int
	resyncCapable bool

	resyncMu       sync.Mutex
	desynced       bool
	lastResyncSent time.Time

	done      chan struct{}
	closeOnce sync.Once
}

func (c *remoteClient) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

func (c *remoteClient) isDesynced() bool {
	c.resyncMu.Lock()
	d := c.desynced
	c.resyncMu.Unlock()
	return d
}

func (c *remoteClient) markDesynced() {
	c.resyncMu.Lock()
	c.desynced = true
	c.resyncMu.Unlock()
	select {
	case c.resyncWake <- struct{}{}:
	default:
	}
}

func (c *remoteClient) enqueueControl(fr brokerFrame) {
	select {
	case c.ctrlSend <- fr:
	default:
		// Control queue is dedicated and never shares slots with bulk msgOut frames;
		// if still full, drop the oldest queued control frame so latest state wins.
		select {
		case evicted := <-c.ctrlSend:
			if evicted.flushed != nil {
				close(evicted.flushed)
			}
		default:
		}
		select {
		case c.ctrlSend <- fr:
		default:
			if fr.flushed != nil {
				close(fr.flushed)
			}
		}
	}
}

func (c *remoteClient) enqueueControlBlocking(fr brokerFrame, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case c.ctrlSend <- fr:
		return true
	case <-c.done:
		return false
	case <-timer.C:
		return false
	}
}

type sessionBroker struct {
	ln          net.Listener
	token       string
	pid         uint32
	childPID    uint32
	title       string
	shell       string
	cwd         string
	startedAt   time.Time
	sessionPath string

	ring          *vtRingBuffer
	oscTracker    oscStateTracker
	queryStripper terminalQueryStripper
	pty         terminalPTY
	autoRetry   *autoRetryWatcher
	authWatcher *authPromptWatcher

	onLocalTitle      func(title string)
	onLocalRestore    func()
	headless          bool
	dataQueueCap      int
	resyncMinInterval time.Duration

	mu           sync.Mutex
	ptyWriteMu   sync.Mutex
	resizeMu     sync.Mutex
	clients      map[*remoteClient]struct{}
	resizeOwner  *remoteClient
	localCols    uint16
	localRows    uint16
	lastActivity time.Time
	closed       bool
}

func newSessionBroker(p terminalPTY, title, shell, cwd string, localCols, localRows uint16) (*sessionBroker, error) {
	return newSessionBrokerWithHeadless(p, title, shell, cwd, localCols, localRows, false)
}

func newSessionBrokerWithHeadless(p terminalPTY, title, shell, cwd string, localCols, localRows uint16, headless bool) (*sessionBroker, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local broker: %w", err)
	}
	now := time.Now()
	tok := randomHexToken(32)
	b := &sessionBroker{
		ln:           ln,
		token:        tok,
		pid:          uint32(os.Getpid()),
		childPID:     p.ChildPID(),
		title:        title,
		shell:        shell,
		cwd:          cwd,
		headless:     headless,
		startedAt:    now,
		lastActivity: now,
		ring:         newVTRingBuffer(8 * 1024 * 1024),
		pty:          p,
		clients:      make(map[*remoteClient]struct{}),
		localCols:         localCols,
		localRows:         localRows,
		dataQueueCap:      defaultBrokerDataQueueCap,
		resyncMinInterval: defaultBrokerResyncMinWait,
	}
	sf := SessionFile{
		PID:       b.pid,
		ChildPID:  b.childPID,
		Addr:      ln.Addr().String(),
		Token:     tok,
		Title:     title,
		Shell:     shell,
		Cwd:       cwd,
		Headless:  headless,
		StartedAt: now,
	}
	sp, err := writeSessionFile(sf)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	b.sessionPath = sp
	b.autoRetry = newAutoRetryWatcher(
		int(localCols), int(localRows),
		defaultAutoRetryConfig(),
		func() bool {
			if !hasProcessInTree(b.childPID, "agy") {
				return false
			}
			if b.pty.EchoState() == "disabled" {
				return false
			}
			if b.authWatcher != nil && b.authWatcher.HasActivePrompt() {
				return false
			}
			return true
		},
		func(data []byte) error {
			b.TouchActivity()
			b.ptyWriteMu.Lock()
			defer b.ptyWriteMu.Unlock()
			_, err := b.pty.Write(data)
			return err
		},
		func(st AutoRetryState) {
			b.broadcastRetryState(st)
		},
	)
	b.autoRetry.SetConfigReloader(loadEffectiveAutoRetryConfig)
	b.autoRetry.SetSessionBusyHook(func() bool {
		return isAgySessionBusyOrReviewing(uint32(os.Getpid()))
	})
	b.autoRetry.SetAtomicSendHook(func(prompt []byte, enterDelay time.Duration, enter []byte) error {
		b.TouchActivity()
		b.ptyWriteMu.Lock()
		defer b.ptyWriteMu.Unlock()
		if b.pty.EchoState() == "disabled" || (b.authWatcher != nil && b.authWatcher.HasActivePrompt()) {
			return errors.New("skipped auto-retry while terminal is waiting for secret input")
		}
		if len(prompt) > 0 {
			if _, err := b.pty.Write(prompt); err != nil {
				return err
			}
		}
		if enterDelay > 0 {
			time.Sleep(enterDelay)
		}
		if len(enter) > 0 {
			if _, err := b.pty.Write(enter); err != nil {
				return err
			}
		}
		return nil
	})
	b.authWatcher = newAuthPromptWatcher(
		b.pid,
		func() ([]string, int, int) {
			if b.autoRetry != nil {
				return b.autoRetry.SnapshotScreenLines()
			}
			return nil, 0, 0
		},
		func() string {
			return b.pty.EchoState()
		},
		func() string {
			return findForegroundProcess(b.childPID, b.shell)
		},
	)
	go b.acceptLoop()
	return b, nil
}

func (b *sessionBroker) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	clients := make([]*remoteClient, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.clients = make(map[*remoteClient]struct{})
	b.mu.Unlock()

	_ = b.ln.Close()
	if b.autoRetry != nil {
		b.autoRetry.Close()
	}
	if b.authWatcher != nil {
		b.authWatcher.Close()
	}
	for _, c := range clients {
		c.close()
	}
	if b.sessionPath != "" {
		_ = os.Remove(b.sessionPath)
	}
}

func (b *sessionBroker) TouchActivity() {
	b.mu.Lock()
	b.lastActivity = time.Now()
	b.mu.Unlock()
}

func (b *sessionBroker) SetLocalTitleHook(fn func(title string)) {
	b.mu.Lock()
	b.onLocalTitle = fn
	b.mu.Unlock()
}

// SetLocalRestoreHook registers a callback invoked on the host terminal right before
// restoring PTY size from a remote resize back to the desktop viewport dimensions.
func (b *sessionBroker) SetLocalRestoreHook(fn func()) {
	b.mu.Lock()
	b.onLocalRestore = fn
	b.mu.Unlock()
}

// InAltScreen reports whether the PTY output stream is currently inside an alternate
// screen buffer (?1049/?1047/?47), tracked reliably across arbitrary chunk boundaries.
func (b *sessionBroker) InAltScreen() bool {
	if b == nil || b.ring == nil {
		return false
	}
	return b.ring.InAltScreen()
}

func (b *sessionBroker) broadcastSizeNotify(cols, rows uint16, exclude *remoteClient) {
	if cols == 0 || rows == 0 {
		return
	}
	payload := make([]byte, 4)
	binary.BigEndian.PutUint16(payload[0:2], cols)
	binary.BigEndian.PutUint16(payload[2:4], rows)
	frame := brokerFrame{typ: msgSizeNotify, data: payload}

	b.mu.Lock()
	clients := make([]*remoteClient, 0, len(b.clients))
	for c := range b.clients {
		if c != exclude {
			clients = append(clients, c)
		}
	}
	b.mu.Unlock()

	for _, c := range clients {
		c.enqueueControl(frame)
	}
}

// applyLocalSizeRestoreLocked must be called with b.resizeMu held and b.mu NOT held.
func (b *sessionBroker) applyLocalSizeRestoreLocked(cols, rows uint16, restoreHook func()) {
	curCols, curRows := b.pty.Size()
	changed := curCols != cols || curRows != rows
	widened := curCols > 0 && curCols < cols
	// Only wipe outer desktop ghost columns when an alternate-screen TUI is active;
	// normal shell screens reflow naturally via ConPTY without clearing visible output.
	if widened && restoreHook != nil && !b.headless && b.InAltScreen() {
		restoreHook()
	}
	if changed {
		_ = b.pty.Resize(cols, rows)
		if b.autoRetry != nil {
			b.autoRetry.Resize(int(cols), int(rows))
		}
		b.broadcastSizeNotify(cols, rows, nil)
	}
}

func (b *sessionBroker) reclaimLocalSizeIfRemoteOwned() {
	b.resizeMu.Lock()
	defer b.resizeMu.Unlock()

	b.mu.Lock()
	if b.resizeOwner == nil {
		b.mu.Unlock()
		return
	}
	b.resizeOwner = nil
	localCols, localRows := b.localCols, b.localRows
	restoreHook := b.onLocalRestore
	b.mu.Unlock()

	b.applyLocalSizeRestoreLocked(localCols, localRows, restoreHook)
}

func (b *sessionBroker) OnLocalInput(data []byte) {
	b.TouchActivity()
	if b.autoRetry != nil {
		b.autoRetry.OnUserInput(data)
	}
	if b.authWatcher != nil && isMeaningfulUserInput(data) {
		b.authWatcher.OnInput()
	}
}

// WriteLocalInput records local stdin activity and writes to the PTY under ptyWriteMu so
// interactive desktop keystrokes never interleave with atomic auto-retry or remote writes.
func (b *sessionBroker) WriteLocalInput(data []byte) error {
	b.OnLocalInput(data)
	if !b.headless && isMeaningfulUserInput(data) {
		b.reclaimLocalSizeIfRemoteOwned()
	}
	b.ptyWriteMu.Lock()
	defer b.ptyWriteMu.Unlock()
	_, err := b.pty.Write(data)
	return err
}

func (b *sessionBroker) currentBaseTitle() string {
	dynTitle, _ := b.oscTracker.State()
	if dynTitle != "" {
		return dynTitle
	}
	return b.title
}

func (b *sessionBroker) broadcastRetryState(st AutoRetryState) {
	b.mu.Lock()
	titleHook := b.onLocalTitle
	clients := make([]*remoteClient, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.mu.Unlock()

	if titleHook != nil {
		base := b.currentBaseTitle()
		switch st.Status {
		case "counting":
			titleHook(fmt.Sprintf("⏳ %ds后重试(%d/%d) · %s", st.RemainingSec, st.Attempt, st.MaxAttempts, base))
		case "retrying":
			titleHook(fmt.Sprintf("↻ 重试中(%d/%d) · %s", st.Attempt, st.MaxAttempts, base))
		default:
			titleHook(base)
		}
	}

	if len(clients) == 0 {
		return
	}
	payload, err := json.Marshal(st)
	if err != nil {
		return
	}
	frame := brokerFrame{typ: msgRetryState, data: payload}
	for _, c := range clients {
		c.enqueueControl(frame)
	}
}

func (b *sessionBroker) OnLocalResize(cols, rows uint16) {
	b.resizeMu.Lock()
	defer b.resizeMu.Unlock()

	b.mu.Lock()
	b.localCols = cols
	b.localRows = rows
	wasRemoteOwner := b.resizeOwner != nil
	if !b.headless && wasRemoteOwner {
		b.resizeOwner = nil
	}
	hasRemoteOwner := b.resizeOwner != nil
	var restoreHook func()
	if wasRemoteOwner {
		restoreHook = b.onLocalRestore
	}
	b.mu.Unlock()

	if !hasRemoteOwner {
		b.applyLocalSizeRestoreLocked(cols, rows, restoreHook)
	}
}

func (b *sessionBroker) SnapshotInfo() SessionInfo {
	cols, rows := b.pty.Size()
	b.mu.Lock()
	viewers := len(b.clients)
	attachViewers := 0
	for c := range b.clients {
		if c.clientID == "ssh-attach" {
			attachViewers++
		}
	}
	lastAct := b.lastActivity
	b.mu.Unlock()

	dynTitle, dynCwd := b.oscTracker.State()
	title := dynTitle
	if title == "" {
		title = b.title
	}
	cwd := dynCwd
	if cwd == "" {
		cwd = queryProcessCwd(b.childPID)
	}
	if cwd == "" {
		cwd = b.cwd
	}

	fg := findForegroundProcess(b.childPID, b.shell)
	var retryPtr *AutoRetryState
	if b.autoRetry != nil {
		st := b.autoRetry.State()
		if st.Active() {
			retryPtr = &st
		}
	}
	return SessionInfo{
		PID:              b.pid,
		ChildPID:         b.childPID,
		Addr:             b.ln.Addr().String(),
		Title:            title,
		Shell:            b.shell,
		Foreground:       fg,
		Cwd:              cwd,
		Cols:             cols,
		Rows:             rows,
		Headless:         b.headless,
		Viewers:          viewers,
		AttachViewers:    attachViewers,
		StartedAt:        b.startedAt,
		LastActivity:     lastAct,
		AutoRetryCapable: true,
		SnapLimitCapable: true,
		SecretCapable:    true,
		SeqCapable:       true,
		CurrentSeq:       b.ring.CurrentSeq(),
		AutoRetry:        retryPtr,
	}
}

// Broadcast sends mirrored output to the ring buffer and all attached remote clients.
// It is strictly non-blocking so a slow remote client can NEVER stall the local terminal.
// Writing to the ring buffer and enqueuing to registered clients are serialized under b.mu
// with client registration so newly attached clients never miss bytes between snapshot and live stream.
func (b *sessionBroker) Broadcast(raw []byte) {
	if len(raw) == 0 {
		return
	}
	b.oscTracker.Feed(raw)
	filtered := b.queryStripper.Filter(raw)
	if len(filtered) == 0 {
		return
	}
	if b.autoRetry != nil {
		b.autoRetry.Feed(filtered)
	}
	if b.authWatcher != nil {
		b.authWatcher.OnOutput()
	}

	b.mu.Lock()
	b.lastActivity = time.Now()
	seq := b.ring.Write(filtered)
	if len(b.clients) == 0 {
		b.mu.Unlock()
		return
	}
	cp := make([]byte, len(filtered))
	copy(cp, filtered)
	frame := brokerFrame{typ: msgOut, data: cp, seq: seq}
	for c := range b.clients {
		if c.isDesynced() {
			// Already desynced: stop queuing fragmented chunks; writer will emit a clean resync snapshot.
			continue
		}
		select {
		case c.dataSend <- frame:
		default:
			// Slow consumer queue full: mark desynced instead of dropping an arbitrary middle chunk
			// that could slice multi-byte UTF-8 or ANSI CSI/OSC sequences in half.
			c.markDesynced()
		}
	}
	b.mu.Unlock()
}

func (b *sessionBroker) acceptLoop() {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		go b.handleConn(conn)
	}
}

func (b *sessionBroker) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := readFrame(conn)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	if typ == msgInfoReq {
		if subtle.ConstantTimeCompare(payload, []byte(b.token)) != 1 {
			_ = writeFrame(conn, msgAuthErr, []byte("invalid token"))
			return
		}
		infoBytes, _ := json.Marshal(b.SnapshotInfo())
		_ = writeFrame(conn, msgInfoResp, infoBytes)
		return
	}

	if typ == msgDetachReq {
		var dreq detachRequest
		if err := json.Unmarshal(payload, &dreq); err != nil {
			_ = writeFrame(conn, msgAuthErr, []byte("bad detach payload"))
			return
		}
		if subtle.ConstantTimeCompare([]byte(dreq.Token), []byte(b.token)) != 1 {
			_ = writeFrame(conn, msgAuthErr, []byte("invalid token"))
			return
		}
		b.mu.Lock()
		var toClose []*remoteClient
		for c := range b.clients {
			if dreq.AllClients || c.clientID == "ssh-attach" {
				toClose = append(toClose, c)
				delete(b.clients, c)
			}
		}
		b.mu.Unlock()
		for _, c := range toClose {
			c.close()
		}
		respBytes, _ := json.Marshal(detachResponse{OK: true, Detached: len(toClose)})
		_ = writeFrame(conn, msgDetachResp, respBytes)
		return
	}

	if typ != msgAuth {
		_ = writeFrame(conn, msgAuthErr, []byte("expected auth"))
		return
	}
	var req authRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = writeFrame(conn, msgAuthErr, []byte("bad auth payload"))
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(b.token)) != 1 {
		_ = writeFrame(conn, msgAuthErr, []byte("invalid token"))
		return
	}

	dataCap := b.dataQueueCap
	if dataCap <= 0 {
		dataCap = defaultBrokerDataQueueCap
	}
	client := &remoteClient{
		conn:          conn,
		ctrlSend:      make(chan brokerFrame, defaultBrokerCtrlQueueCap),
		dataSend:      make(chan brokerFrame, dataCap),
		resyncWake:    make(chan struct{}, 1),
		readonly:      req.ReadOnly,
		clientID:      req.Client,
		maxSnapBytes:  req.MaxSnapBytes,
		resyncCapable: req.ResyncCapable,
		done:          make(chan struct{}),
	}

	// Atomically capture snapshot + seq and register client under b.mu so no Broadcast bytes
	// can ever be dropped or duplicated between initial snapshot and live stream.
	var (
		snap       []byte
		snapSeq    uint64
		needResync bool
	)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if !req.NoSnap && !req.NoOut {
		if req.LastSeq > 0 {
			snap, snapSeq, needResync = b.ring.SnapshotSince(req.LastSeq, req.MaxSnapBytes)
		} else {
			snap, snapSeq = b.ring.SnapshotWithSeq(req.MaxSnapBytes)
		}
	} else {
		snapSeq = b.ring.CurrentSeq()
	}
	if !req.NoOut {
		b.clients[client] = struct{}{}
	}
	b.mu.Unlock()

	defer func() {
		client.close()
		b.resizeMu.Lock()
		defer b.resizeMu.Unlock()

		b.mu.Lock()
		delete(b.clients, client)
		needRestore := false
		localCols, localRows := b.localCols, b.localRows
		restoreHook := b.onLocalRestore
		if b.resizeOwner == client {
			b.resizeOwner = nil
			needRestore = true
		}
		b.mu.Unlock()
		if needRestore {
			b.applyLocalSizeRestoreLocked(localCols, localRows, restoreHook)
		}
	}()

	// Preserve the exact wire byte-sequence invariant for seq-tracking clients (e.g. web.go):
	//   - On msgAuthOK: client initializes lastSeq = info.CurrentSeq.
	//   - On msgOut(p): client advances lastSeq += uint64(len(p)).
	//   - On msgResync(seq, snap): client sets lastSeq = seq.
	// Therefore:
	//   1) When sending an incremental delta (req.LastSeq > 0 && !needResync && len(snap) > 0)
	//      as msgOut, info.CurrentSeq is set to snapSeq - uint64(len(snap)) (== req.LastSeq) so
	//      advancing by len(snap) lands precisely on snapSeq with zero double-counting.
	//   2) When sending an initial/fallback snapshot (req.LastSeq == 0 or needResync) to a
	//      ResyncCapable client, deliver it via msgResync(snapSeq, snap) so reset prefixes or
	//      tail-trimming can never desynchronize lastSeq from vtRingBuffer.CurrentSeq().
	info := b.SnapshotInfo()
	sendSnapAsResync := len(snap) > 0 && client.resyncCapable && (needResync || req.LastSeq == 0)
	if len(snap) > 0 && !needResync && req.LastSeq > 0 && uint64(len(snap)) <= snapSeq {
		info.CurrentSeq = snapSeq - uint64(len(snap))
	} else {
		info.CurrentSeq = snapSeq
	}
	info.NeedResync = needResync
	infoBytes, _ := json.Marshal(info)
	if err := writeFrame(conn, msgAuthOK, infoBytes); err != nil {
		return
	}
	if len(snap) > 0 {
		if sendSnapAsResync {
			if err := writeResyncPayload(conn, snapSeq, snap); err != nil {
				return
			}
		} else {
			// Chunk snapshots well below maxFrameSize (4MB) because vtRingBuffer holds up to 8MB.
			if err := writeChunkedOut(conn, snap); err != nil {
				return
			}
		}
	}
	if !req.NoOut && b.autoRetry != nil {
		if st := b.autoRetry.State(); st.Active() {
			if stBytes, merr := json.Marshal(st); merr == nil {
				if err := writeFrame(conn, msgRetryState, stBytes); err != nil {
					return
				}
			}
		}
	}

	// Writer goroutine for outbound control & data frames with strict control-channel priority
	// and throttled full-resync recovery for desynced slow consumers.
	go b.runClientWriter(client)

	// Reader loop for inbound remote input / control messages.
	for {
		mtyp, mpay, err := readFrame(conn)
		if err != nil {
			return
		}
		switch mtyp {
		case msgIn:
			b.mu.Lock()
			ro := client.readonly
			b.mu.Unlock()
			if !ro && len(mpay) > 0 {
				b.TouchActivity()
				if b.autoRetry != nil {
					b.autoRetry.OnUserInput(mpay)
				}
				if b.authWatcher != nil && isMeaningfulUserInput(mpay) {
					b.authWatcher.OnInput()
				}
				b.ptyWriteMu.Lock()
				_, werr := b.pty.Write(mpay)
				b.ptyWriteMu.Unlock()
				clear(mpay)
				if werr != nil {
					return
				}
			} else {
				clear(mpay)
			}
		case msgSecretIn:
			sendSecretResp := func(status string) {
				client.enqueueControlBlocking(brokerFrame{typ: msgSecretResp, data: []byte(status)}, 2*time.Second)
			}
			b.mu.Lock()
			ro := client.readonly
			b.mu.Unlock()
			if ro || len(mpay) < 2 {
				clear(mpay)
				sendSecretResp("rejected")
				continue
			}
			requireEchoDisabled := (mpay[0] & 1) != 0
			secretBytes := mpay[1:]
			b.ptyWriteMu.Lock()
			if requireEchoDisabled {
				if st := b.pty.EchoState(); st != "disabled" {
					b.ptyWriteMu.Unlock()
					clear(mpay)
					sendSecretResp("echo_confirm_required:" + st)
					continue
				}
			}
			_, werr := b.pty.Write(secretBytes)
			b.ptyWriteMu.Unlock()
			clear(mpay)
			if werr != nil {
				flushed := make(chan struct{})
				if client.enqueueControlBlocking(brokerFrame{typ: msgSecretResp, data: []byte("write_error"), flushed: flushed}, 500*time.Millisecond) {
					timer := time.NewTimer(500 * time.Millisecond)
					select {
					case <-flushed:
					case <-client.done:
					case <-timer.C:
					}
					timer.Stop()
				}
				return
			}
			b.TouchActivity()
			if b.autoRetry != nil {
				b.autoRetry.OnUserInput([]byte("\r"))
			}
			if b.authWatcher != nil {
				b.authWatcher.OnInput()
			}
			sendSecretResp("ok")
		case msgRetryCtrl:
			b.mu.Lock()
			ro := client.readonly
			b.mu.Unlock()
			if !ro && b.autoRetry != nil {
				switch string(mpay) {
				case "cancel":
					b.autoRetry.Cancel()
				case "retry_now":
					b.autoRetry.RetryNow()
				case "reload_config":
					b.autoRetry.ApplyConfig(defaultAutoRetryConfigForce())
				}
			}
		case msgResize:
			if len(mpay) == 4 {
				cols := binary.BigEndian.Uint16(mpay[0:2])
				rows := binary.BigEndian.Uint16(mpay[2:4])
				cols, rows = clampTerminalSizeU16(cols, rows)
				b.resizeMu.Lock()
				b.mu.Lock()
				if client.readonly {
					b.mu.Unlock()
					b.resizeMu.Unlock()
					continue
				}
				b.resizeOwner = client
				b.mu.Unlock()
				_ = b.pty.Resize(cols, rows)
				if b.autoRetry != nil {
					b.autoRetry.Resize(int(cols), int(rows))
				}
				b.broadcastSizeNotify(cols, rows, client)
				b.resizeMu.Unlock()
			}
		case msgRestoreSize:
			b.resizeMu.Lock()
			b.mu.Lock()
			localCols, localRows := b.localCols, b.localRows
			wasOwner := b.resizeOwner == client
			if wasOwner {
				b.resizeOwner = nil
			}
			restoreHook := b.onLocalRestore
			b.mu.Unlock()
			if wasOwner {
				b.applyLocalSizeRestoreLocked(localCols, localRows, restoreHook)
			}
			b.resizeMu.Unlock()
		case msgSetMode:
			if len(mpay) >= 1 {
				ro := mpay[0] != 0
				b.resizeMu.Lock()
				b.mu.Lock()
				client.readonly = ro
				var releaseOwner bool
				var localCols, localRows uint16
				var restoreHook func()
				if ro && b.resizeOwner == client {
					b.resizeOwner = nil
					releaseOwner = true
					localCols, localRows = b.localCols, b.localRows
					restoreHook = b.onLocalRestore
				}
				b.mu.Unlock()
				if releaseOwner {
					b.applyLocalSizeRestoreLocked(localCols, localRows, restoreHook)
				}
				b.resizeMu.Unlock()
			}
		case msgPing:
			client.enqueueControlBlocking(brokerFrame{typ: msgPong, data: mpay}, 2*time.Second)
		}
	}
}

func writeChunkedOut(conn net.Conn, data []byte) error {
	const snapChunkBytes = 1024 * 1024
	for off := 0; off < len(data); off += snapChunkBytes {
		end := off + snapChunkBytes
		if end > len(data) {
			end = len(data)
		}
		if err := writeFrame(conn, msgOut, data[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func writeResyncPayload(conn net.Conn, seq uint64, snap []byte) error {
	const maxResyncData = maxFrameSize - 8
	if len(snap) > maxResyncData {
		inAlt := detectFinalAltScreen(snap)
		bodyBudget := maxResyncData - len(resyncResetPrefix) - len(seqAltEnter1) - len(resyncClearScreen) - 64
		aligned := alignTrimmedVTStart(snap[len(snap)-bodyBudget:])
		rebuilt := make([]byte, 0, maxResyncData)
		rebuilt = append(rebuilt, resyncResetPrefix...)
		if inAlt {
			rebuilt = append(rebuilt, seqAltEnter1...)
		} else {
			rebuilt = append(rebuilt, seqAltExit1...)
		}
		rebuilt = append(rebuilt, resyncClearScreen...)
		rebuilt = append(rebuilt, aligned...)
		snap = rebuilt
	}
	payload := make([]byte, 8+len(snap))
	binary.BigEndian.PutUint64(payload[0:8], seq)
	copy(payload[8:], snap)
	return writeFrame(conn, msgResync, payload)
}

func (b *sessionBroker) runClientWriter(client *remoteClient) {
	writeAndFlush := func(fr brokerFrame) bool {
		var err error
		if fr.typ == msgOut && len(fr.data) > 1024*1024 {
			err = writeChunkedOut(client.conn, fr.data)
		} else {
			err = writeFrame(client.conn, fr.typ, fr.data)
		}
		if fr.flushed != nil {
			close(fr.flushed)
		}
		if err != nil {
			client.close()
			return false
		}
		return true
	}

	minWait := b.resyncMinInterval
	if minWait <= 0 {
		minWait = defaultBrokerResyncMinWait
	}

	for {
		// Strict priority: always drain control frames before bulk PTY data or resyncs.
		select {
		case <-client.done:
			return
		case fr := <-client.ctrlSend:
			if !writeAndFlush(fr) {
				return
			}
			continue
		default:
		}

		if client.isDesynced() {
			// Discard obsolete pre-resync fragments so the client never receives torn chunks.
		drainPre:
			for {
				select {
				case <-client.dataSend:
				default:
					break drainPre
				}
			}

			client.resyncMu.Lock()
			waitDur := minWait - time.Since(client.lastResyncSent)
			client.resyncMu.Unlock()
			if waitDur > 0 {
				timer := time.NewTimer(waitDur)
				select {
				case <-client.done:
					timer.Stop()
					return
				case fr := <-client.ctrlSend:
					timer.Stop()
					if !writeAndFlush(fr) {
						return
					}
					continue
				case <-timer.C:
				}
			}

			// Atomically capture full aligned resync snapshot, clear desynced, and drop any
			// queued msgOut already covered by snapSeq so live streaming resumes seamlessly.
			maxSnap := client.maxSnapBytes
			if maxSnap <= 0 || maxSnap > 1536*1024 {
				maxSnap = 1536 * 1024
			}
			b.mu.Lock()
			snap, snapSeq := b.ring.ResyncSnapshot(maxSnap)
			client.resyncMu.Lock()
			client.desynced = false
			client.lastResyncSent = time.Now()
			client.resyncMu.Unlock()
		drainCovered:
			for {
				select {
				case <-client.dataSend:
				default:
					break drainCovered
				}
			}
			b.mu.Unlock()

			var err error
			if client.resyncCapable {
				err = writeResyncPayload(client.conn, snapSeq, snap)
			} else {
				err = writeChunkedOut(client.conn, snap)
			}
			if err != nil {
				client.close()
				return
			}
			continue
		}

		select {
		case <-client.done:
			return
		case fr := <-client.ctrlSend:
			if !writeAndFlush(fr) {
				return
			}
		case <-client.resyncWake:
			continue
		case fr := <-client.dataSend:
			if client.isDesynced() {
				continue
			}
			if !writeAndFlush(fr) {
				return
			}
		}
	}
}
