package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	msgAuth        byte = 1
	msgAuthOK      byte = 2
	msgAuthErr     byte = 3
	msgOut         byte = 4
	msgIn          byte = 5
	msgResize      byte = 6
	msgRestoreSize byte = 7
	msgSetMode     byte = 8
	msgInfoReq     byte = 9
	msgInfoResp    byte = 10
	msgPing        byte = 11
	msgPong        byte = 12
	msgRetryState  byte = 13
	msgRetryCtrl   byte = 14
	msgSecretIn    byte = 15
	msgSecretResp  byte = 16
	msgSizeNotify  byte = 17
	msgDetachReq   byte = 18
	msgDetachResp  byte = 19
	msgResync      byte = 20

	maxFrameSize = 4 * 1024 * 1024
)

type SessionFile struct {
	PID       uint32    `json:"pid"`
	ChildPID  uint32    `json:"child_pid"`
	Addr      string    `json:"addr"`
	Token     string    `json:"token"`
	Title     string    `json:"title"`
	Shell     string    `json:"shell"`
	Cwd       string    `json:"cwd"`
	Headless  bool      `json:"headless,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type SessionInfo struct {
	PID              uint32          `json:"pid"`
	ChildPID         uint32          `json:"child_pid"`
	Addr             string          `json:"addr"`
	Title            string          `json:"title"`
	Shell            string          `json:"shell"`
	Foreground       string          `json:"foreground"`
	Cwd              string          `json:"cwd"`
	Cols             uint16          `json:"cols"`
	Rows             uint16          `json:"rows"`
	Headless         bool            `json:"headless,omitempty"`
	Viewers          int             `json:"viewers"`
	AttachViewers    int             `json:"attach_viewers,omitempty"`
	StartedAt        time.Time       `json:"started_at"`
	LastActivity     time.Time       `json:"last_activity"`
	AutoRetryCapable bool            `json:"auto_retry_capable,omitempty"`
	SnapLimitCapable bool            `json:"snap_limit_capable,omitempty"`
	SecretCapable    bool            `json:"secret_capable,omitempty"`
	AltMouseCapable  bool            `json:"alt_mouse_capable,omitempty"`
	SeqCapable       bool            `json:"seq_capable,omitempty"`
	CurrentSeq       uint64          `json:"current_seq,omitempty"`
	NeedResync       bool            `json:"need_resync,omitempty"`
	AutoRetry        *AutoRetryState `json:"auto_retry,omitempty"`
}

type authRequest struct {
	Token         string `json:"token"`
	ReadOnly      bool   `json:"readonly"`
	NoSnap        bool   `json:"nosnap,omitempty"`
	NoOut         bool   `json:"no_out,omitempty"`
	MaxSnapBytes  int    `json:"max_snap_bytes,omitempty"`
	LastSeq       uint64 `json:"last_seq,omitempty"`
	ResyncCapable bool   `json:"resync_capable,omitempty"`
	Client        string `json:"client"`
}

type detachRequest struct {
	Token      string `json:"token"`
	AllClients bool   `json:"all_clients,omitempty"`
}

type detachResponse struct {
	OK       bool   `json:"ok"`
	Detached int    `json:"detached"`
	Error    string `json:"error,omitempty"`
}

func randomHexToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sessionsDir() string {
	if envDir := strings.TrimSpace(os.Getenv("IFLYTERM_SESSIONS_DIR")); envDir != "" {
		_ = os.MkdirAll(envDir, 0700)
		return envDir
	}
	d := filepath.Join(stateRootDir(), "sessions")
	_ = os.MkdirAll(d, 0700)
	return d
}

var (
	// Overridable in unit tests for deterministic session-file corruption recovery tests.
	sessionCorruptRetryDelay = 50 * time.Millisecond
	sessionProcessAliveFn    = isProcessAlive
)

func writeSessionFile(sf SessionFile) (string, error) {
	p := filepath.Join(sessionsDir(), fmt.Sprintf("%d.json", sf.PID))
	data, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return "", err
	}
	if err := atomicWriteFile(p, data); err != nil {
		return "", err
	}
	return p, nil
}

func parseSessionFilePIDFromName(name string) (uint32, bool) {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if stem == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(stem, 10, 32)
	if err != nil || v == 0 {
		return 0, false
	}
	return uint32(v), true
}

func loadLiveSessionFiles() []SessionFile {
	dir := sessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var result []SessionFile
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var sf SessionFile
		valid := err == nil && json.Unmarshal(raw, &sf) == nil && sf.PID > 0
		if !valid {
			// Guard against transient concurrent writes or Windows sharing races:
			// wait briefly and re-read once before treating the file as corrupt.
			if sessionCorruptRetryDelay > 0 {
				time.Sleep(sessionCorruptRetryDelay)
			}
			raw2, err2 := os.ReadFile(p)
			if err2 != nil {
				continue
			}
			var sf2 SessionFile
			if json.Unmarshal(raw2, &sf2) == nil && sf2.PID > 0 {
				sf = sf2
				valid = true
			} else {
				// Only remove confirmed corrupt files when no live process owns that PID.
				if pidFromName, ok := parseSessionFilePIDFromName(e.Name()); ok && sessionProcessAliveFn(pidFromName) {
					continue
				}
				_ = os.Remove(p)
				continue
			}
		}
		if !sessionProcessAliveFn(sf.PID) {
			_ = os.Remove(p)
			continue
		}
		result = append(result, sf)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].StartedAt.Before(result[j].StartedAt)
	})
	return result
}

func writeFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxFrameSize {
		return errors.New("frame too large")
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxFrameSize {
		return 0, nil, fmt.Errorf("frame size %d exceeds limit", n)
	}
	var payload []byte
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return hdr[0], payload, nil
}

// vtRingBuffer keeps the last capBytes of VT output plus monotonic byte offsets
// and a cross-chunk VT parser tracking alt-screen (?1049/?1047/?47), RIS (\x1bc),
// and full-screen clears (CSI 2J) so newly attached or resynced clients see clean state.
type vtRingBuffer struct {
	mu             sync.Mutex
	buf            []byte
	capBytes       int
	totalWritten   uint64
	normalResetSeq uint64
	altResetSeq    uint64
	inAltScreen    bool

	// Cross-chunk VT state machine (aligned with vtMouseModeTracker):
	// 0=normal, 1=ESC, 2=CSI, 3=OSC, 4=OSC_ESC, 5=DCS/SOS/PM/APC, 6=DCS_ESC
	pState      int
	csiBuf      []byte
	csiOverflow bool
	skipLen     int
	escStartSeq uint64
}

func newVTRingBuffer(capBytes int) *vtRingBuffer {
	return &vtRingBuffer{
		capBytes: capBytes,
		buf:      make([]byte, 0, capBytes),
	}
}

var (
	seqAltEnter1 = []byte("\x1b[?1049h")
	seqAltEnter2 = []byte("\x1b[?47h")
	seqAltEnter3 = []byte("\x1b[?1047h")
	seqAltExit1  = []byte("\x1b[?1049l")
	seqAltExit2  = []byte("\x1b[?47l")
	seqAltExit3  = []byte("\x1b[?1047l")
	seqClearAll  = []byte("\x1b[2J")
	seqRIS       = []byte("\x1bc")

	// resyncResetPrefix terminates any dangling synchronized-update (?2026l),
	// OSC/DCS/APC string (ST = ESC \), SGR attribute, OSC 8 hyperlink, and hidden cursor.
	resyncResetPrefix = []byte("\x1b[?2026l\x1b\\\x1b[0m\x1b]8;;\x1b\\\x1b[?25h")
	resyncClearScreen = []byte("\x1b[2J\x1b[H")
)

func (r *vtRingBuffer) handleEscDispatchLocked(b byte, posSeq uint64) {
	switch b {
	case '[':
		r.pState = 2
		r.csiBuf = r.csiBuf[:0]
		r.csiOverflow = false
	case 'c':
		// RIS (Full Reset) exits alternate screen and resets both normal and alt snapshot boundaries.
		r.inAltScreen = false
		if r.escStartSeq >= r.normalResetSeq {
			r.normalResetSeq = r.escStartSeq
		}
		if r.escStartSeq >= r.altResetSeq {
			r.altResetSeq = r.escStartSeq
		}
		r.pState = 0
	case ']':
		r.pState = 3
		r.skipLen = 0
	case 'P', 'X', '^', '_':
		r.pState = 5
		r.skipLen = 0
	case 0x1b:
		r.escStartSeq = posSeq
		r.pState = 1
	default:
		r.pState = 0
	}
}

func (r *vtRingBuffer) handleCSILocked(params []byte, final byte) {
	// DEC private mode set/reset (?47 / ?1047 / ?1049).
	if (final == 'h' || final == 'l') && len(params) >= 2 && params[0] == '?' {
		for i := 1; i < len(params); i++ {
			c := params[i]
			if (c < '0' || c > '9') && c != ';' {
				return
			}
		}
		enable := final == 'h'
		val := 0
		hasDigit := false
		applyParam := func(p int) {
			switch p {
			case 47, 1047, 1049:
				r.inAltScreen = enable
				if enable && r.escStartSeq >= r.altResetSeq {
					r.altResetSeq = r.escStartSeq
				}
			}
		}
		for i := 1; i < len(params); i++ {
			c := params[i]
			if c == ';' {
				if hasDigit {
					applyParam(val)
					val = 0
					hasDigit = false
				}
				continue
			}
			hasDigit = true
			if val < 100000 {
				val = val*10 + int(c-'0')
			}
		}
		if hasDigit {
			applyParam(val)
		}
		return
	}
	// CSI 2J full-screen clear while inside alt-screen advances only altResetSeq so exiting
	// alt-screen later never replays an unpaired alt-screen frame onto the normal screen.
	if final == 'J' && r.inAltScreen && bytes.Equal(params, []byte("2")) {
		if r.escStartSeq > r.altResetSeq {
			r.altResetSeq = r.escStartSeq
		}
	}
}

func (r *vtRingBuffer) feedTrackerLocked(p []byte, baseSeq uint64) {
	if r.pState == 0 && bytes.IndexByte(p, 0x1b) < 0 {
		return
	}
	for i, b := range p {
		posSeq := baseSeq + uint64(i)
		switch r.pState {
		case 0:
			if b == 0x1b {
				r.escStartSeq = posSeq
				r.pState = 1
			}
		case 1:
			r.handleEscDispatchLocked(b, posSeq)
		case 2:
			switch {
			case b >= 0x20 && b <= 0x3F:
				if !r.csiOverflow {
					if len(r.csiBuf) < 64 {
						r.csiBuf = append(r.csiBuf, b)
					} else {
						r.csiOverflow = true
						r.csiBuf = r.csiBuf[:0]
					}
				}
			case b >= 0x40 && b <= 0x7E:
				if !r.csiOverflow {
					r.handleCSILocked(r.csiBuf, b)
				}
				r.csiBuf = r.csiBuf[:0]
				r.csiOverflow = false
				r.pState = 0
			case b == 0x1b:
				r.csiBuf = r.csiBuf[:0]
				r.csiOverflow = false
				r.escStartSeq = posSeq
				r.pState = 1
			case b == 0x18 || b == 0x1a:
				r.csiBuf = r.csiBuf[:0]
				r.csiOverflow = false
				r.pState = 0
			case b < 0x20:
				// Per ECMA-48, C0 controls execute without aborting CSI.
			default:
				r.csiBuf = r.csiBuf[:0]
				r.csiOverflow = false
				r.pState = 0
			}
		case 3:
			if b == 0x07 || b == 0x18 || b == 0x1a {
				r.pState = 0
				r.skipLen = 0
			} else if b == 0x1b {
				r.pState = 4
			} else {
				r.skipLen++
				if r.skipLen > 4096 {
					r.pState = 0
					r.skipLen = 0
				}
			}
		case 4:
			r.skipLen = 0
			if b == '\\' {
				r.pState = 0
			} else {
				r.escStartSeq = posSeq - 1
				r.handleEscDispatchLocked(b, posSeq)
			}
		case 5:
			if b == 0x18 || b == 0x1a {
				r.pState = 0
				r.skipLen = 0
			} else if b == 0x1b {
				r.pState = 6
			} else {
				r.skipLen++
				if r.skipLen > 4096 {
					r.pState = 0
					r.skipLen = 0
				}
			}
		case 6:
			r.skipLen = 0
			if b == '\\' {
				r.pState = 0
			} else {
				r.escStartSeq = posSeq - 1
				r.handleEscDispatchLocked(b, posSeq)
			}
		}
	}
}

func (r *vtRingBuffer) Write(p []byte) uint64 {
	if len(p) == 0 {
		r.mu.Lock()
		seq := r.totalWritten
		r.mu.Unlock()
		return seq
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	baseSeq := r.totalWritten
	r.feedTrackerLocked(p, baseSeq)

	if len(p) >= r.capBytes {
		r.buf = append(r.buf[:0], p[len(p)-r.capBytes:]...)
	} else if len(r.buf)+len(p) <= r.capBytes {
		r.buf = append(r.buf, p...)
	} else {
		overflow := len(r.buf) + len(p) - r.capBytes
		copy(r.buf, r.buf[overflow:])
		r.buf = r.buf[:len(r.buf)-overflow]
		r.buf = append(r.buf, p...)
	}
	r.totalWritten += uint64(len(p))
	return r.totalWritten
}

func (r *vtRingBuffer) CurrentSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.totalWritten
}

func (r *vtRingBuffer) InAltScreen() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inAltScreen
}

// alignTrimmedVTStart advances a sliced tail buffer past any fragmented UTF-8 rune,
// dangling escape terminator (ST), or mid-CSI/OSC fragment so replay begins on a clean boundary.
func alignTrimmedVTStart(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	// Skip stray leading ST (`ESC \`) if the slice cut right before an OSC/DCS terminator.
	if len(data) >= 2 && data[0] == 0x1b && data[1] == '\\' {
		data = data[2:]
		if len(data) == 0 {
			return data
		}
	}

	limit := len(data)
	if limit > 512 {
		limit = 512
	}
	if nl := bytes.IndexByte(data[:limit], '\n'); nl >= 0 && nl+1 < len(data) {
		data = data[nl+1:]
	} else if data[0] != 0x1b {
		// In full-screen TUIs (which redraw via cursor-positioning CSI rather than '\n')
		// or when slicing mid-CSI / mid-OSC8, advance to the first ESC boundary within 512 bytes.
		if esc := bytes.IndexByte(data[:limit], 0x1b); esc > 0 {
			data = data[esc:]
			if len(data) >= 2 && data[0] == 0x1b && data[1] == '\\' {
				data = data[2:]
			}
		}
	}

	// Ensure the leading byte starts a valid UTF-8 rune (never a continuation byte or truncated lead).
	for len(data) > 0 {
		b := data[0]
		if b < 0x80 {
			break
		}
		if (b & 0xC0) == 0x80 {
			data = data[1:]
			continue
		}
		ru, size := utf8.DecodeRune(data)
		if ru == utf8.RuneError && size == 1 {
			data = data[1:]
			continue
		}
		break
	}
	return data
}

func detectFinalAltScreen(raw []byte) bool {
	var tr vtMouseModeTracker
	tr.Feed(raw)
	return tr.AltScreen()
}

// trimVTSnapshotTail caps an arbitrary VT snapshot stream to roughly maxBytes from the tail
// while preserving clean line/UTF-8 boundaries, SGR/OSC8 resets, and active alt-screen state.
func trimVTSnapshotTail(raw []byte, maxBytes int) []byte {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw
	}
	inAlt := detectFinalAltScreen(raw)
	data := alignTrimmedVTStart(raw[len(raw)-maxBytes:])
	resetPrefix := []byte("\x1b[0m\x1b]8;;\x1b\\")
	needAlt := inAlt && !bytes.HasPrefix(data, seqAltEnter1) && !bytes.HasPrefix(data, seqAltEnter2) && !bytes.HasPrefix(data, seqAltEnter3)
	extra := len(resetPrefix)
	if needAlt {
		extra += len(seqAltEnter1)
	}
	out := make([]byte, 0, extra+len(data))
	out = append(out, resetPrefix...)
	if needAlt {
		out = append(out, seqAltEnter1...)
	}
	out = append(out, data...)
	return out
}

func (r *vtRingBuffer) Snapshot() []byte {
	return r.SnapshotLimit(0)
}

func (r *vtRingBuffer) snapshotLocked(maxBytes int, forResync bool) ([]byte, uint64) {
	seq := r.totalWritten
	if len(r.buf) == 0 {
		if !forResync {
			return nil, seq
		}
		out := make([]byte, 0, len(resyncResetPrefix)+len(seqAltEnter1)+len(resyncClearScreen))
		out = append(out, resyncResetPrefix...)
		if r.inAltScreen {
			out = append(out, seqAltEnter1...)
		} else {
			out = append(out, seqAltExit1...)
		}
		out = append(out, resyncClearScreen...)
		return out, seq
	}
	startSeq := r.totalWritten - uint64(len(r.buf))
	sliceStart := 0
	trimmed := false
	activeResetSeq := r.normalResetSeq
	if r.inAltScreen {
		activeResetSeq = r.altResetSeq
	}
	if activeResetSeq > startSeq && activeResetSeq < r.totalWritten {
		sliceStart = int(activeResetSeq - startSeq)
	} else if len(r.buf) > 1536*1024 {
		// Cap unbounded scrollback replay to last 1.5 MiB when no recent reset boundary exists.
		sliceStart = len(r.buf) - 1536*1024
		trimmed = true
	}
	data := r.buf[sliceStart:]
	effCap := maxBytes
	if forResync && effCap <= 0 {
		// Resync frames always stay well below maxFrameSize (4 MiB) even if activeResetSeq is ancient.
		effCap = 1536 * 1024
	}
	if effCap > 0 && len(data) > effCap {
		data = data[len(data)-effCap:]
		trimmed = true
	}
	if trimmed && len(data) > 0 {
		data = alignTrimmedVTStart(data)
	}

	hasAltPrefix := bytes.HasPrefix(data, seqAltEnter1) || bytes.HasPrefix(data, seqAltEnter2) || bytes.HasPrefix(data, seqAltEnter3)
	needAlt := r.inAltScreen && !hasAltPrefix

	if forResync {
		altEnterSeq := seqAltEnter1
		resyncData := data
		if r.inAltScreen {
			// Always enter alt-screen BEFORE clearing screen so a slow consumer still on
			// the normal screen never has its normal scrollback wiped before switching buffers.
			switch {
			case bytes.HasPrefix(resyncData, seqAltEnter1):
				altEnterSeq = seqAltEnter1
				resyncData = resyncData[len(seqAltEnter1):]
			case bytes.HasPrefix(resyncData, seqAltEnter2):
				altEnterSeq = seqAltEnter2
				resyncData = resyncData[len(seqAltEnter2):]
			case bytes.HasPrefix(resyncData, seqAltEnter3):
				altEnterSeq = seqAltEnter3
				resyncData = resyncData[len(seqAltEnter3):]
			}
		}
		extra := len(resyncResetPrefix) + len(resyncClearScreen) + len(altEnterSeq)
		out := make([]byte, 0, extra+len(resyncData))
		out = append(out, resyncResetPrefix...)
		if r.inAltScreen {
			out = append(out, altEnterSeq...)
		} else {
			// Explicitly exit alt-screen in case the slow consumer dropped an earlier ?1049l.
			out = append(out, seqAltExit1...)
		}
		out = append(out, resyncClearScreen...)
		out = append(out, resyncData...)
		return out, seq
	}

	// Always reset SGR and close any dangling OSC 8 hyperlink before replaying snapshot.
	resetPrefix := []byte("\x1b[0m\x1b]8;;\x1b\\")
	extra := len(resetPrefix)
	if needAlt {
		extra += len(seqAltEnter1)
	}
	out := make([]byte, 0, extra+len(data))
	out = append(out, resetPrefix...)
	if needAlt {
		out = append(out, seqAltEnter1...)
	}
	out = append(out, data...)
	return out, seq
}

func (r *vtRingBuffer) SnapshotLimit(maxBytes int) []byte {
	data, _ := r.SnapshotWithSeq(maxBytes)
	return data
}

func (r *vtRingBuffer) SnapshotWithSeq(maxBytes int) ([]byte, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked(maxBytes, false)
}

// ResyncSnapshot builds a self-healing full-screen resync payload prefixed with
// safe state resets (?2026l, ST, SGR0, OSC8 close, cursor show) and clear-screen.
func (r *vtRingBuffer) ResyncSnapshot(maxBytes int) ([]byte, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked(maxBytes, true)
}

// SnapshotSince returns the exact incremental byte delta since lastSeq if lastSeq is still
// inside the ring buffer window (and within maxBytes); otherwise returns needResync=true
// alongside a full aligned ResyncSnapshot.
func (r *vtRingBuffer) SnapshotSince(lastSeq uint64, maxBytes int) (data []byte, curSeq uint64, needResync bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	curSeq = r.totalWritten
	if lastSeq == curSeq {
		return nil, curSeq, false
	}
	startSeq := r.totalWritten - uint64(len(r.buf))
	if lastSeq < startSeq || lastSeq > curSeq {
		snap, s := r.snapshotLocked(maxBytes, true)
		return snap, s, true
	}
	delta := r.buf[int(lastSeq-startSeq):]
	if maxBytes > 0 && len(delta) > maxBytes {
		snap, s := r.snapshotLocked(maxBytes, true)
		return snap, s, true
	}
	cp := make([]byte, len(delta))
	copy(cp, delta)
	return cp, curSeq, false
}

// oscStateTracker parses OSC 0 / OSC 2 (terminal window/tab title) and
// OSC 9;9 (Windows Terminal CWD) across arbitrary chunk boundaries.
type oscStateTracker struct {
	mu       sync.Mutex
	state    int // 0=normal, 1=saw ESC, 2=in OSC, 3=in OSC saw ESC
	oscBuf   []byte
	title    string
	cwd      string
}

func (t *oscStateTracker) Feed(p []byte) {
	if len(p) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	for _, b := range p {
		switch t.state {
		case 0:
			if b == 0x1b {
				t.state = 1
			}
		case 1:
			if b == ']' {
				t.state = 2
				t.oscBuf = t.oscBuf[:0]
			} else if b == 0x1b {
				t.state = 1
			} else {
				t.state = 0
			}
		case 2:
			if b == 0x07 {
				t.handleOSC(t.oscBuf)
				t.oscBuf = t.oscBuf[:0]
				t.state = 0
			} else if b == 0x1b {
				t.state = 3
			} else {
				if len(t.oscBuf) < 1024 {
					t.oscBuf = append(t.oscBuf, b)
				} else {
					// Overlong OSC (e.g. clipboard OSC 52): abandon until next ESC.
					t.oscBuf = t.oscBuf[:0]
					t.state = 0
				}
			}
		case 3:
			if b == '\\' {
				t.handleOSC(t.oscBuf)
				t.oscBuf = t.oscBuf[:0]
				t.state = 0
			} else if b == ']' {
				t.oscBuf = t.oscBuf[:0]
				t.state = 2
			} else {
				t.oscBuf = t.oscBuf[:0]
				t.state = 0
			}
		}
	}
}

func (t *oscStateTracker) handleOSC(body []byte) {
	s := string(body)
	if strings.HasPrefix(s, "0;") || strings.HasPrefix(s, "2;") {
		title := strings.TrimSpace(s[2:])
		if title != "" {
			t.title = title
		}
	} else if strings.HasPrefix(s, "9;9;") {
		cwd := strings.TrimSpace(s[4:])
		if cwd != "" {
			t.cwd = cwd
		}
	} else if strings.HasPrefix(s, "7;") {
		// Standard Unix/macOS/Linux OSC 7: file://hostname/path/to/dir
		rawURI := strings.TrimSpace(s[2:])
		if u, err := url.Parse(rawURI); err == nil && strings.EqualFold(u.Scheme, "file") && u.Path != "" {
			p := u.Path
			if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = filepath.FromSlash(p[1:])
			}
			if p != "" {
				t.cwd = p
			}
		}
	}
}

func (t *oscStateTracker) State() (title, cwd string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.title, t.cwd
}

func extractLastOSCTitle(raw []byte) string {
	var tr oscStateTracker
	tr.Feed(raw)
	title, _ := tr.State()
	return title
}

// webLinkSanitizer transforms the mirrored VT stream sent to Web browsers:
//   - Strips OSC 8 `file://` hyperlinks and suppresses SGR underline (4 / 4:x) within them,
//     since remote browsers cannot open local `file://` paths and file paths look cleaner without underlines.
//   - Preserves `http://` / `https://` OSC 8 hyperlinks intact (rendered with solid underlines via CSS).
// Stateful across arbitrary chunk boundaries.
type webLinkSanitizer struct {
	state      int // 0=normal, 1=ESC, 2=OSC, 3=OSC_ESC, 4=CSI
	seqBuf     []byte
	inFileLink bool
}

func (s *webLinkSanitizer) Filter(in []byte) []byte {
	if len(in) == 0 {
		return in
	}
	out := make([]byte, 0, len(in))
	for _, b := range in {
		switch s.state {
		case 0:
			if b == 0x1b {
				s.state = 1
				s.seqBuf = append(s.seqBuf[:0], b)
			} else {
				out = append(out, b)
			}
		case 1:
			if b == ']' {
				s.state = 2
				s.seqBuf = append(s.seqBuf, b)
			} else if b == '[' {
				s.state = 4
				s.seqBuf = append(s.seqBuf, b)
			} else if b == 0x1b {
				out = append(out, s.seqBuf...)
				s.seqBuf = append(s.seqBuf[:0], b)
			} else {
				out = append(out, s.seqBuf...)
				out = append(out, b)
				s.seqBuf = s.seqBuf[:0]
				s.state = 0
			}
		case 2: // inside OSC
			s.seqBuf = append(s.seqBuf, b)
			if b == 0x07 {
				out = s.flushOSC(out, 1)
				s.state = 0
			} else if b == 0x1b {
				s.state = 3
			} else if len(s.seqBuf) > 4096 {
				out = append(out, s.seqBuf...)
				s.seqBuf = s.seqBuf[:0]
				s.state = 0
			}
		case 3: // saw ESC inside OSC
			s.seqBuf = append(s.seqBuf, b)
			if b == '\\' {
				out = s.flushOSC(out, 2)
				s.state = 0
			} else {
				out = append(out, s.seqBuf...)
				s.seqBuf = s.seqBuf[:0]
				s.state = 0
			}
		case 4: // inside CSI
			s.seqBuf = append(s.seqBuf, b)
			if b >= 0x40 && b <= 0x7E {
				out = s.flushCSI(out, b)
				s.state = 0
			} else if len(s.seqBuf) > 128 {
				out = append(out, s.seqBuf...)
				s.seqBuf = s.seqBuf[:0]
				s.state = 0
			}
		}
	}
	return out
}

func (s *webLinkSanitizer) flushOSC(out []byte, termLen int) []byte {
	// seqBuf starts with ESC ] and ends with BEL (termLen=1) or ESC \ (termLen=2).
	if len(s.seqBuf) >= 2+termLen {
		body := string(s.seqBuf[2 : len(s.seqBuf)-termLen])
		if strings.HasPrefix(body, "8;") {
			rest := body[2:]
			if semi := strings.IndexByte(rest, ';'); semi >= 0 {
				uri := strings.TrimSpace(rest[semi+1:])
				lowerURI := strings.ToLower(uri)
				if uri == "" {
					if s.inFileLink {
						s.inFileLink = false
						s.seqBuf = s.seqBuf[:0]
						return out
					}
				} else if strings.HasPrefix(lowerURI, "file://") {
					s.inFileLink = true
					s.seqBuf = s.seqBuf[:0]
					// Also clear any pre-existing underline attribute (e.g. \x1b[4m emitted before OSC 8).
					return append(out, "\x1b[24m"...)
				} else {
					s.inFileLink = false
				}
			}
		}
	}
	out = append(out, s.seqBuf...)
	s.seqBuf = s.seqBuf[:0]
	return out
}

func (s *webLinkSanitizer) flushCSI(out []byte, final byte) []byte {
	if s.inFileLink && final == 'm' && len(s.seqBuf) >= 3 {
		params := string(s.seqBuf[2 : len(s.seqBuf)-1])
		if params != "" {
			parts := strings.Split(params, ";")
			kept := make([]string, 0, len(parts))
			changed := false
			for _, part := range parts {
				if part == "4" || strings.HasPrefix(part, "4:") {
					changed = true
					continue
				}
				kept = append(kept, part)
			}
			if changed {
				s.seqBuf = s.seqBuf[:0]
				if len(kept) == 0 {
					return out
				}
				out = append(out, 0x1b, '[')
				out = append(out, strings.Join(kept, ";")...)
				out = append(out, 'm')
				return out
			}
		}
	}
	out = append(out, s.seqBuf...)
	s.seqBuf = s.seqBuf[:0]
	return out
}

// terminalQueryStripper removes active terminal query sequences (DSR, DA1/DA2/DA3,
// DECRQM, XTVERSION, Kitty keyboard query, XTWINOPS, OSC color queries, DCS XTGETTCAP/DECRQSS)
// ONLY from the mirrored copy sent to remote clients so remote xterm.js/attach viewers never
// send duplicate responses (such as DECRPM `ESC[?2026;0$y`) into the shell stdin alongside
// the local terminal. It carries incomplete trailing ESC sequences across chunk boundaries.
type terminalQueryStripper struct {
	pending []byte
}

func (s *terminalQueryStripper) Filter(in []byte) []byte {
	if len(in) == 0 {
		return nil
	}
	if len(s.pending) == 0 && !bytes.ContainsRune(in, 0x1b) {
		return in
	}
	var src []byte
	if len(s.pending) > 0 {
		src = make([]byte, 0, len(s.pending)+len(in))
		src = append(src, s.pending...)
		src = append(src, in...)
		s.pending = s.pending[:0]
	} else {
		src = in
	}
	out, rem := stripTerminalQueriesWithCarry(src, true)
	if len(rem) > 0 {
		s.pending = append(s.pending[:0], rem...)
	}
	return out
}

// stripTerminalQueries removes active terminal query sequences in a single buffer without carry.
func stripTerminalQueries(in []byte) []byte {
	if !bytes.ContainsRune(in, 0x1b) {
		return in
	}
	out, _ := stripTerminalQueriesWithCarry(in, false)
	return out
}

func isOSCColorQueryBody(body []byte) bool {
	// OSC 10..19 ; ?
	if len(body) == 4 && body[0] == '1' && body[1] >= '0' && body[1] <= '9' && body[2] == ';' && body[3] == '?' {
		return true
	}
	// OSC 4 ; <colorIndex> ; ?
	if bytes.HasPrefix(body, []byte("4;")) && bytes.HasSuffix(body, []byte(";?")) {
		mid := body[2 : len(body)-2]
		if len(mid) > 0 && len(mid) <= 4 {
			for _, b := range mid {
				if b < '0' || b > '9' {
					return false
				}
			}
			return true
		}
	}
	return false
}

func isCSIQuery(params, inter []byte, final byte) bool {
	if len(inter) == 0 {
		switch final {
		case 'n':
			// CSI 5 n / CSI 6 n / CSI ? 6 n (Device Status Report / CPR)
			return bytes.Equal(params, []byte("6")) || bytes.Equal(params, []byte("5")) || bytes.Equal(params, []byte("?6"))
		case 'c':
			// CSI c / CSI 0 c (DA1), CSI > c / CSI > 0 c (DA2), CSI = c / CSI = 0 c (DA3)
			return len(params) == 0 || bytes.Equal(params, []byte("0")) ||
				bytes.Equal(params, []byte(">")) || bytes.Equal(params, []byte(">0")) ||
				bytes.Equal(params, []byte("=")) || bytes.Equal(params, []byte("=0"))
		case 'q':
			// CSI > q / CSI > 0 q (XTVERSION)
			return bytes.Equal(params, []byte(">")) || bytes.Equal(params, []byte(">0"))
		case 'u':
			// CSI ? u (Kitty keyboard protocol query)
			return bytes.Equal(params, []byte("?"))
		case 't':
			// CSI 14 t / CSI 16 t / CSI 18 t (XTWINOPS size queries)
			return bytes.Equal(params, []byte("14")) || bytes.Equal(params, []byte("16")) || bytes.Equal(params, []byte("18"))
		}
		return false
	}
	// CSI ? Ps $ p / CSI Ps $ p (DECRQM: Request DEC Private / ANSI Mode, e.g. ESC[?2026$p)
	if final == 'p' && bytes.Equal(inter, []byte("$")) {
		p := params
		if len(p) > 0 && p[0] == '?' {
			p = p[1:]
		}
		if len(p) > 0 && len(p) <= 6 {
			for _, b := range p {
				if b < '0' || b > '9' {
					return false
				}
			}
			return true
		}
	}
	return false
}

func stripTerminalQueriesWithCarry(in []byte, allowCarry bool) ([]byte, []byte) {
	const maxQueryCarry = 64
	out := make([]byte, 0, len(in))
	i := 0
	n := len(in)
	for i < n {
		if in[i] != 0x1b {
			out = append(out, in[i])
			i++
			continue
		}
		if i+1 >= n {
			if allowCarry {
				return out, in[i:]
			}
			out = append(out, in[i])
			break
		}
		next := in[i+1]
		switch next {
		case '[':
			// Scan CSI sequence: ESC [ <params 0x30-0x3F>* <intermediates 0x20-0x2F>* <final 0x40-0x7E>
			j := i + 2
			for j < n && in[j] >= 0x30 && in[j] <= 0x3F {
				j++
			}
			paramEnd := j
			for j < n && in[j] >= 0x20 && in[j] <= 0x2F {
				j++
			}
			interEnd := j
			if j >= n {
				if allowCarry && n-i <= maxQueryCarry {
					return out, in[i:]
				}
				out = append(out, in[i:]...)
				return out, nil
			}
			if in[j] >= 0x40 && in[j] <= 0x7E {
				if isCSIQuery(in[i+2:paramEnd], in[paramEnd:interEnd], in[j]) {
					i = j + 1
					continue
				}
			}
		case ']':
			// OSC 10..19;? and OSC 4;<n>;? (BEL or ST)
			j := i + 2
			termLen := 0
			for j < n {
				if in[j] == 0x07 {
					termLen = 1
					break
				}
				if in[j] == 0x1b {
					if j+1 >= n {
						if allowCarry && n-i <= maxQueryCarry {
							return out, in[i:]
						}
						break
					}
					if in[j+1] == '\\' {
						termLen = 2
						break
					}
					break
				}
				j++
			}
			if termLen == 0 {
				if allowCarry && j >= n && n-i <= maxQueryCarry {
					return out, in[i:]
				}
			} else {
				if isOSCColorQueryBody(in[i+2 : j]) {
					i = j + termLen
					continue
				}
			}
		case 'P':
			// DCS + q ... ST (XTGETTCAP) or DCS $ q ... ST (DECRQSS)
			if i+3 >= n {
				if allowCarry && n-i <= maxQueryCarry {
					return out, in[i:]
				}
			} else if (in[i+2] == '+' || in[i+2] == '$') && in[i+3] == 'q' {
				j := i + 4
				termLen := 0
				for j < n {
					if in[j] == 0x1b {
						if j+1 >= n {
							if allowCarry && n-i <= maxQueryCarry {
								return out, in[i:]
							}
							break
						}
						if in[j+1] == '\\' {
							termLen = 2
							break
						}
						break
					}
					j++
				}
				if termLen == 0 {
					if allowCarry && j >= n && n-i <= maxQueryCarry {
						return out, in[i:]
					}
				} else {
					i = j + termLen
					continue
				}
			}
		}
		out = append(out, in[i])
		i++
	}
	return out, nil
}
