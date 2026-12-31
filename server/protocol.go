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
	"strings"
	"sync"
	"time"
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
	AutoRetry        *AutoRetryState `json:"auto_retry,omitempty"`
}

type authRequest struct {
	Token        string `json:"token"`
	ReadOnly     bool   `json:"readonly"`
	NoSnap       bool   `json:"nosnap,omitempty"`
	NoOut        bool   `json:"no_out,omitempty"`
	MaxSnapBytes int    `json:"max_snap_bytes,omitempty"`
	Client       string `json:"client"`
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

func writeSessionFile(sf SessionFile) (string, error) {
	p := filepath.Join(sessionsDir(), fmt.Sprintf("%d.json", sf.PID))
	data, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(p, data, 0600); err != nil {
		return "", err
	}
	return p, nil
}

func loadLiveSessionFiles() []SessionFile {
	entries, err := os.ReadDir(sessionsDir())
	if err != nil {
		return nil
	}
	var result []SessionFile
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		p := filepath.Join(sessionsDir(), e.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var sf SessionFile
		if err := json.Unmarshal(raw, &sf); err != nil {
			_ = os.Remove(p)
			continue
		}
		if !isProcessAlive(sf.PID) {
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

// vtRingBuffer keeps the last capBytes of VT output plus alt-screen / reset markers
// so newly attached remote clients immediately see clean context.
type vtRingBuffer struct {
	mu           sync.Mutex
	buf          []byte
	capBytes     int
	totalWritten uint64
	lastResetSeq uint64
	inAltScreen  bool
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
	seqAltExit1  = []byte("\x1b[?1049l")
	seqAltExit2  = []byte("\x1b[?47l")
	seqClearAll  = []byte("\x1b[2J")
	seqRIS       = []byte("\x1bc")
)

func (r *vtRingBuffer) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	baseSeq := r.totalWritten
	if idx := bytes.LastIndex(p, seqAltEnter1); idx >= 0 {
		r.inAltScreen = true
		r.lastResetSeq = baseSeq + uint64(idx)
	}
	if idx := bytes.LastIndex(p, seqAltEnter2); idx >= 0 {
		r.inAltScreen = true
		if baseSeq+uint64(idx) > r.lastResetSeq {
			r.lastResetSeq = baseSeq + uint64(idx)
		}
	}
	if idx := bytes.LastIndex(p, seqAltExit1); idx >= 0 {
		if baseSeq+uint64(idx) >= r.lastResetSeq {
			r.inAltScreen = false
		}
	}
	if idx := bytes.LastIndex(p, seqAltExit2); idx >= 0 {
		if baseSeq+uint64(idx) >= r.lastResetSeq {
			r.inAltScreen = false
		}
	}
	if idx := bytes.LastIndex(p, seqRIS); idx >= 0 {
		r.inAltScreen = false
		if baseSeq+uint64(idx) > r.lastResetSeq {
			r.lastResetSeq = baseSeq + uint64(idx)
		}
	}
	if r.inAltScreen {
		if idx := bytes.LastIndex(p, seqClearAll); idx >= 0 {
			if baseSeq+uint64(idx) > r.lastResetSeq {
				r.lastResetSeq = baseSeq + uint64(idx)
			}
		}
	}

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
}

func alignTrimmedVTStart(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	// Avoid slicing mid-UTF-8 or mid-escape sequence (e.g. broken OSC 8 / CSI).
	limit := len(data)
	if limit > 512 {
		limit = 512
	}
	if nl := bytes.IndexByte(data[:limit], '\n'); nl >= 0 && nl+1 < len(data) {
		return data[nl+1:]
	}
	// In full-screen TUIs (which redraw with cursor-positioning CSI rather than '\n'),
	// skip any partial escape sequence tail before the first ESC boundary within 256 bytes.
	if data[0] != 0x1b {
		escLimit := len(data)
		if escLimit > 256 {
			escLimit = 256
		}
		if esc := bytes.IndexByte(data[:escLimit], 0x1b); esc > 0 {
			return data[esc:]
		}
	}
	for len(data) > 0 && (data[0]&0xC0) == 0x80 {
		data = data[1:]
	}
	return data
}

func detectFinalAltScreen(raw []byte) bool {
	enterPos := bytes.LastIndex(raw, seqAltEnter1)
	if idx := bytes.LastIndex(raw, seqAltEnter2); idx > enterPos {
		enterPos = idx
	}
	if enterPos < 0 {
		return false
	}
	exitPos := bytes.LastIndex(raw, seqAltExit1)
	if idx := bytes.LastIndex(raw, seqAltExit2); idx > exitPos {
		exitPos = idx
	}
	if idx := bytes.LastIndex(raw, seqRIS); idx > exitPos {
		exitPos = idx
	}
	return enterPos > exitPos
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
	needAlt := inAlt && !bytes.HasPrefix(data, seqAltEnter1) && !bytes.HasPrefix(data, seqAltEnter2)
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

func (r *vtRingBuffer) SnapshotLimit(maxBytes int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.buf) == 0 {
		return nil
	}
	startSeq := r.totalWritten - uint64(len(r.buf))
	sliceStart := 0
	trimmed := false
	if r.lastResetSeq > startSeq && r.lastResetSeq < r.totalWritten {
		sliceStart = int(r.lastResetSeq - startSeq)
	} else if len(r.buf) > 1536*1024 {
		// Cap initial replay to last 1.5 MiB so newly attached clients get rich scrollback.
		sliceStart = len(r.buf) - 1536*1024
		trimmed = true
	}
	data := r.buf[sliceStart:]
	if maxBytes > 0 && len(data) > maxBytes {
		data = data[len(data)-maxBytes:]
		trimmed = true
	}
	if trimmed && len(data) > 0 {
		data = alignTrimmedVTStart(data)
	}

	// Always reset SGR and close any dangling OSC 8 hyperlink before replaying snapshot.
	resetPrefix := []byte("\x1b[0m\x1b]8;;\x1b\\")
	extra := len(resetPrefix)
	needAlt := r.inAltScreen && !bytes.HasPrefix(data, seqAltEnter1) && !bytes.HasPrefix(data, seqAltEnter2)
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
