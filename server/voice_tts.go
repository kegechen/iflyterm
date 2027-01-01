package main

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"math/bits"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	edgeTTSTrustedClientToken = "6A5AA1D4EAFF4E9FB37E23D68491D6F4"
	edgeTTSChromiumVersion    = "143.0.3650.75"
	edgeTTSChromiumMajor      = "143"
	edgeTTSSecMSGECVersion    = "2-" + edgeTTSChromiumVersion
	edgeTTSWSSBase            = "wss://speech.platform.bing.com/consumer/speech/synthesize/readaloud/edge/v1"
	edgeTTSDefaultVoice       = "zh-CN-XiaoxiaoNeural"

	edgeTTSMaxTextRunes      = 500
	edgeTTSMaxAudioBytes     = 2 * 1024 * 1024
	edgeTTSTimeout                = 15 * time.Second
	edgeTTSWarmAttemptBudget      = 1200 * time.Millisecond
	edgeTTSFirstColdAttemptBudget = 2600 * time.Millisecond
	edgeTTSColdAttemptBudget      = 5 * time.Second
	edgeTTSMaxConcurrent          = 4
	edgeTTSWarmConnMaxAge         = 6 * time.Second
	edgeTTSWarmActiveWin          = 45 * time.Second
	edgeTTSHeaderFirstSentence    = "X-Voice-TTS-First"
	edgeTTSWarmFailCooldown  = 15 * time.Second
	edgeTTSCacheMaxItems     = 64
	edgeTTSCacheMaxBytes     = 8 * 1024 * 1024
	edgeTTSCacheMaxRunes     = 80
	edgeTTSCacheTTL          = 10 * time.Minute
)

type voiceTTSVoiceOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Gender string `json:"gender"` // "female" | "male"
}

var voiceTTSAllowedVoices = []voiceTTSVoiceOption{
	{ID: "zh-CN-XiaoxiaoNeural", Label: "晓晓（自然女声 · 默认）", Gender: "female"},
	{ID: "zh-CN-XiaoyiNeural", Label: "晓伊（灵动女声）", Gender: "female"},
	{ID: "zh-CN-YunxiNeural", Label: "云希（自然男声）", Gender: "male"},
	{ID: "zh-CN-YunjianNeural", Label: "云健（沉稳男声）", Gender: "male"},
	{ID: "zh-CN-YunyangNeural", Label: "云扬（播音男声）", Gender: "male"},
}

var (
	reEdgeRateParam  = regexp.MustCompile(`^[+-]\d{1,2}%$`)
	reEdgePitchParam = regexp.MustCompile(`^[+-]\d{1,2}Hz$`)
)

type edgeTTSCacheEntry struct {
	key       string
	audio     []byte
	expiresAt time.Time
}

type edgeTTSWarmConn struct {
	conn      *websocket.Conn
	createdAt time.Time
	reaper    *time.Timer
}

type edgeTTSService struct {
	mu               sync.Mutex
	clockSkewSec     float64
	sem              chan struct{}
	synthesizeFn     func(ctx context.Context, text, voice, rate, pitch string) ([]byte, error)
	synthesizeOnceFn func(ctx context.Context, text, voice, rate, pitch string, coldBudget time.Duration) ([]byte, *http.Response, bool, error)
	perf             *voicePerfStore

	cacheMu    sync.Mutex
	cacheMap   map[string]*list.Element
	cacheList  *list.List
	cacheBytes int

	warmMu         sync.Mutex
	warmConn       *edgeTTSWarmConn
	warmDialing    bool
	warmClosed     bool
	warmFailUntil  time.Time
	lastActivityAt time.Time
	disablePrewarm bool
}

func newEdgeTTSService() *edgeTTSService {
	return &edgeTTSService{
		sem:       make(chan struct{}, edgeTTSMaxConcurrent),
		cacheMap:  make(map[string]*list.Element),
		cacheList: list.New(),
	}
}

func (s *edgeTTSService) cacheKey(text, voice, rate, pitch string) string {
	return voice + "|" + rate + "|" + pitch + "|" + text
}

func (s *edgeTTSService) getCachedAudio(text, voice, rate, pitch string) ([]byte, bool) {
	if s == nil || utf8.RuneCountInString(text) > edgeTTSCacheMaxRunes {
		return nil, false
	}
	key := s.cacheKey(text, voice, rate, pitch)
	now := time.Now()
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cacheMap == nil || s.cacheList == nil {
		return nil, false
	}
	el, ok := s.cacheMap[key]
	if !ok {
		return nil, false
	}
	ent := el.Value.(*edgeTTSCacheEntry)
	if now.After(ent.expiresAt) {
		s.cacheList.Remove(el)
		delete(s.cacheMap, key)
		s.cacheBytes -= len(ent.audio)
		return nil, false
	}
	s.cacheList.MoveToFront(el)
	out := make([]byte, len(ent.audio))
	copy(out, ent.audio)
	return out, true
}

func (s *edgeTTSService) putCachedAudio(text, voice, rate, pitch string, audio []byte) {
	if s == nil || len(audio) == 0 || len(audio) > 256*1024 || utf8.RuneCountInString(text) > edgeTTSCacheMaxRunes {
		return
	}
	key := s.cacheKey(text, voice, rate, pitch)
	cp := make([]byte, len(audio))
	copy(cp, audio)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cacheMap == nil {
		s.cacheMap = make(map[string]*list.Element)
	}
	if s.cacheList == nil {
		s.cacheList = list.New()
	}
	if el, ok := s.cacheMap[key]; ok {
		ent := el.Value.(*edgeTTSCacheEntry)
		s.cacheBytes -= len(ent.audio)
		ent.audio = cp
		ent.expiresAt = time.Now().Add(edgeTTSCacheTTL)
		s.cacheBytes += len(cp)
		s.cacheList.MoveToFront(el)
	} else {
		ent := &edgeTTSCacheEntry{
			key:       key,
			audio:     cp,
			expiresAt: time.Now().Add(edgeTTSCacheTTL),
		}
		el := s.cacheList.PushFront(ent)
		s.cacheMap[key] = el
		s.cacheBytes += len(cp)
	}
	for s.cacheList.Len() > edgeTTSCacheMaxItems || s.cacheBytes > edgeTTSCacheMaxBytes {
		back := s.cacheList.Back()
		if back == nil {
			break
		}
		evictEnt := back.Value.(*edgeTTSCacheEntry)
		s.cacheList.Remove(back)
		delete(s.cacheMap, evictEnt.key)
		s.cacheBytes -= len(evictEnt.audio)
	}
}

// Close releases any idle prewarmed standby WebSocket and stops its reaper timer.
func (s *edgeTTSService) Close() {
	if s == nil {
		return
	}
	s.warmMu.Lock()
	s.warmClosed = true
	wc := s.warmConn
	s.warmConn = nil
	s.warmMu.Unlock()
	if wc != nil {
		if wc.reaper != nil {
			wc.reaper.Stop()
		}
		if wc.conn != nil {
			_ = wc.conn.CloseNow()
		}
	}
}

// PrewarmAsync dials a single standby Edge TTS WebSocket (pure TCP+TLS+WS handshake only;
// speech.config + ssml are pipelined together in synthesizeOnce) in the background so the
// next spoken sentence skips ~550ms of connection setup.
func (s *edgeTTSService) PrewarmAsync() {
	if s == nil || s.synthesizeFn != nil {
		return
	}
	now := time.Now()
	s.warmMu.Lock()
	if s.warmClosed || s.disablePrewarm {
		s.warmMu.Unlock()
		return
	}
	s.lastActivityAt = now
	if s.warmDialing || now.Before(s.warmFailUntil) {
		s.warmMu.Unlock()
		return
	}
	var stale *edgeTTSWarmConn
	if s.warmConn != nil {
		if now.Sub(s.warmConn.createdAt) < edgeTTSWarmConnMaxAge {
			s.warmMu.Unlock()
			return
		}
		stale = s.warmConn
		s.warmConn = nil
	}
	s.warmDialing = true
	s.warmMu.Unlock()
	if stale != nil {
		if stale.reaper != nil {
			stale.reaper.Stop()
		}
		if stale.conn != nil {
			_ = stale.conn.CloseNow()
		}
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		conn, resp, err := s.dialEdgeTTSConn(ctx)
		cancel()
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusForbidden {
				s.adjustClockSkewFromResp(resp)
			}
			s.warmMu.Lock()
			s.warmDialing = false
			s.warmFailUntil = time.Now().Add(edgeTTSWarmFailCooldown)
			s.warmMu.Unlock()
			return
		}
		s.warmMu.Lock()
		s.warmDialing = false
		if s.warmClosed || s.disablePrewarm || time.Since(s.lastActivityAt) > edgeTTSWarmActiveWin {
			s.warmMu.Unlock()
			_ = conn.CloseNow()
			return
		}
		wc := &edgeTTSWarmConn{conn: conn, createdAt: time.Now()}
		old := s.warmConn
		s.warmConn = wc
		wc.reaper = time.AfterFunc(edgeTTSWarmConnMaxAge+2*time.Second, func() {
			s.warmMu.Lock()
			if s.warmConn == wc {
				s.warmConn = nil
				s.warmMu.Unlock()
				_ = wc.conn.CloseNow()
				return
			}
			s.warmMu.Unlock()
		})
		s.warmMu.Unlock()
		if old != nil {
			if old.reaper != nil {
				old.reaper.Stop()
			}
			if old.conn != nil {
				_ = old.conn.CloseNow()
			}
		}
	}()
}

func (s *edgeTTSService) takeWarmConn() *websocket.Conn {
	if s == nil {
		return nil
	}
	now := time.Now()
	s.warmMu.Lock()
	s.lastActivityAt = now
	wc := s.warmConn
	s.warmConn = nil
	s.warmMu.Unlock()
	if wc == nil {
		return nil
	}
	if wc.reaper != nil {
		wc.reaper.Stop()
	}
	if wc.conn == nil {
		return nil
	}
	if now.Sub(wc.createdAt) >= edgeTTSWarmConnMaxAge {
		_ = wc.conn.CloseNow()
		return nil
	}
	return wc.conn
}

func isAllowedEdgeVoice(voice string) bool {
	for _, opt := range voiceTTSAllowedVoices {
		if opt.ID == voice {
			return true
		}
	}
	return false
}

func normalizeEdgeTTSVoice(voice string) string {
	v := strings.TrimSpace(voice)
	if v == "" {
		return edgeTTSDefaultVoice
	}
	if isAllowedEdgeVoice(v) {
		return v
	}
	return edgeTTSDefaultVoice
}

func normalizeEdgeTTSRate(rate string) string {
	r := strings.TrimSpace(rate)
	if r == "" || !reEdgeRateParam.MatchString(r) {
		return "+5%"
	}
	return r
}

func normalizeEdgeTTSPitch(pitch string) string {
	p := strings.TrimSpace(pitch)
	if p == "" || !reEdgePitchParam.MatchString(p) {
		return "+0Hz"
	}
	return p
}

func sanitizeTTSSpokenText(raw string) string {
	s := cleanSpokenText(raw)
	// Strip ASCII control chars incompatible with Edge SSML parser.
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' || (r >= 0x20 && r != 0x7f) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *edgeTTSService) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		Text          string `json:"text"`
		Voice         string `json:"voice"`
		Rate          string `json:"rate"`
		Pitch         string `json:"pitch"`
		TraceID       string `json:"trace_id"`
		FirstSentence bool   `json:"first_sentence"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	firstSentence := isFirstSentenceTTSRequest(r, req.FirstSentence)
	traceID := ""
	var perfStart time.Time
	if s.perf != nil && s.perf.IsEnabled() {
		traceID = extractVoiceTraceIDFromRequest(r, req.TraceID, "")
		if traceID != "" {
			perfStart = time.Now()
		}
	}
	cleanText := sanitizeTTSSpokenText(req.Text)
	if cleanText == "" {
		http.Error(w, "empty text", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(cleanText) > edgeTTSMaxTextRunes {
		cleanText = truncateRunes(cleanText, edgeTTSMaxTextRunes)
	}
	voice := normalizeEdgeTTSVoice(req.Voice)
	rate := normalizeEdgeTTSRate(req.Rate)
	pitch := normalizeEdgeTTSPitch(req.Pitch)

	// Fast-path short-phrase LRU cache hit bypasses concurrency semaphore for 0ms receipt delivery.
	if s.synthesizeFn == nil {
		if cached, hit := s.getCachedAudio(cleanText, voice, rate, pitch); hit {
			s.PrewarmAsync()
			if traceID != "" {
				s.perf.RecordServerTTS(traceID, time.Since(perfStart).Milliseconds(), len(cached), "")
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(cached)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cached)
			return
		}
	}

	waitTimer := time.NewTimer(3 * time.Second)
	defer waitTimer.Stop()
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-r.Context().Done():
		return
	case <-waitTimer.C:
		if traceID != "" {
			s.perf.RecordServerTTS(traceID, time.Since(perfStart).Milliseconds(), 0, "tts_busy_429")
		}
		http.Error(w, "tts service busy", http.StatusTooManyRequests)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), edgeTTSTimeout)
	defer cancel()

	var audio []byte
	var err error
	if s.synthesizeFn != nil {
		audio, err = s.synthesizeFn(ctx, cleanText, voice, rate, pitch)
	} else {
		audio, err = s.synthesizeWithOpts(ctx, cleanText, voice, rate, pitch, firstSentence)
		if err == nil && len(audio) > 0 {
			s.putCachedAudio(cleanText, voice, rate, pitch, audio)
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		if traceID != "" {
			kind := "tts_failed"
			if errors.Is(err, context.DeadlineExceeded) {
				kind = "tts_timeout"
			}
			s.perf.RecordServerTTS(traceID, time.Since(perfStart).Milliseconds(), 0, kind)
		}
		http.Error(w, "tts synthesis failed: "+truncateRunes(err.Error(), 120), http.StatusBadGateway)
		return
	}
	if len(audio) == 0 {
		if traceID != "" {
			s.perf.RecordServerTTS(traceID, time.Since(perfStart).Milliseconds(), 0, "tts_empty_audio")
		}
		http.Error(w, "empty tts audio", http.StatusBadGateway)
		return
	}
	if traceID != "" {
		s.perf.RecordServerTTS(traceID, time.Since(perfStart).Milliseconds(), len(audio), "")
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

func (s *edgeTTSService) currentUnixSeconds() float64 {
	s.mu.Lock()
	skew := s.clockSkewSec
	s.mu.Unlock()
	return float64(time.Now().UTC().UnixNano())/1e9 + skew
}

func (s *edgeTTSService) adjustClockSkewFromResp(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	dateHdr := strings.TrimSpace(resp.Header.Get("Date"))
	if dateHdr == "" {
		return false
	}
	serverTime, err := http.ParseTime(dateHdr)
	if err != nil {
		return false
	}
	s.mu.Lock()
	localNow := float64(time.Now().UTC().UnixNano()) / 1e9
	s.clockSkewSec = float64(serverTime.UTC().Unix()) - localNow
	s.mu.Unlock()
	return true
}

func isFirstSentenceTTSRequest(r *http.Request, bodyFlag bool) bool {
	if bodyFlag {
		return true
	}
	if r == nil {
		return false
	}
	hdr := strings.ToLower(strings.TrimSpace(r.Header.Get(edgeTTSHeaderFirstSentence)))
	return hdr == "1" || hdr == "true"
}

func (s *edgeTTSService) synthesize(ctx context.Context, text, voice, rate, pitch string) ([]byte, error) {
	return s.synthesizeWithOpts(ctx, text, voice, rate, pitch, false)
}

func (s *edgeTTSService) synthesizeWithOpts(ctx context.Context, text, voice, rate, pitch string, firstSentence bool) ([]byte, error) {
	maxAttempts := 3
	coldBudget := edgeTTSColdAttemptBudget
	if firstSentence {
		maxAttempts = 2
		coldBudget = edgeTTSFirstColdAttemptBudget
	}
	onceFn := s.synthesizeOnceFn
	if onceFn == nil {
		onceFn = s.synthesizeOnce
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		audio, resp, usedWarm, err := onceFn(ctx, text, voice, rate, pitch, coldBudget)
		if err == nil {
			return audio, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if resp != nil && resp.StatusCode == http.StatusForbidden {
			s.adjustClockSkewFromResp(resp)
		}
		if attempt+1 < maxAttempts {
			// If a prewarmed socket went stale/timed out, immediately retry on a fresh dial with zero backoff.
			if usedWarm {
				continue
			}
			// For first_sentence requests without a warm socket, do NOT sleep 250ms and launch a second cold dial
			// (which would exceed the mobile 2.8s fast-fallback ceiling and occupy s.sem unnecessarily).
			if firstSentence {
				break
			}
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return nil, lastErr
}

func (s *edgeTTSService) dialEdgeTTSConn(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	connID := edgeRandomHex(16)
	muid := strings.ToUpper(edgeRandomHex(16))
	gec := generateEdgeSecMSGECv2(s.currentUnixSeconds())

	wsURL := fmt.Sprintf(
		"%s?TrustedClientToken=%s&ConnectionId=%s&Sec-MS-GEC=%s&Sec-MS-GEC-Version=%s",
		edgeTTSWSSBase,
		edgeTTSTrustedClientToken,
		connID,
		gec,
		edgeTTSSecMSGECVersion,
	)

	headers := http.Header{}
	headers.Set("Pragma", "no-cache")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Origin", "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold")
	headers.Set("User-Agent", fmt.Sprintf(
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36 Edg/%s.0.0.0",
		edgeTTSChromiumMajor, edgeTTSChromiumMajor,
	))
	headers.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	headers.Set("Cookie", "muid="+muid+";")

	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
		return nil, resp, err
	}
	conn.SetReadLimit(edgeTTSMaxAudioBytes + 64*1024)
	// Do NOT send speech.config during prewarm: Edge TTS nodes may silently drop subsequent
	// SSML frames if a connection sits idle after speech.config. We pipeline speech.config + ssml
	// back-to-back in synthesizeOnce with zero extra RTT while still saving ~550ms TCP+TLS+WS dial.
	return conn, nil, nil
}

func (s *edgeTTSService) synthesizeOnce(ctx context.Context, text, voice, rate, pitch string, coldBudget time.Duration) ([]byte, *http.Response, bool, error) {
	conn := s.takeWarmConn()
	usedWarm := conn != nil
	if coldBudget <= 0 {
		coldBudget = edgeTTSColdAttemptBudget
	}
	attemptCtx, cancelAttempt := context.WithTimeout(ctx, coldBudget)
	defer cancelAttempt()

	if conn == nil {
		var resp *http.Response
		var err error
		conn, resp, err = s.dialEdgeTTSConn(attemptCtx)
		if err != nil {
			return nil, resp, false, err
		}
	}
	defer conn.CloseNow()

	// For prewarmed sockets, enforce the tight 1.2s budget ONLY on frame writes + first server frame;
	// once the first frame arrives, immediately switch back to attemptCtx so long utterances are never truncated mid-stream.
	writeAndFirstCtx := attemptCtx
	var cancelFirst context.CancelFunc
	if usedWarm {
		writeAndFirstCtx, cancelFirst = context.WithTimeout(attemptCtx, edgeTTSWarmAttemptBudget)
		defer cancelFirst()
	}

	tsStr := edgeDateToString(time.Unix(int64(s.currentUnixSeconds()), 0).UTC())
	cfgMsg := fmt.Sprintf(
		"X-Timestamp:%s\r\nContent-Type:application/json; charset=utf-8\r\nPath:speech.config\r\n\r\n"+
			`{"context":{"synthesis":{"audio":{"metadataoptions":{"sentenceBoundaryEnabled":"false","wordBoundaryEnabled":"false"},"outputFormat":"audio-24khz-48kbitrate-mono-mp3"}}}}`+"\r\n",
		tsStr,
	)
	if err := conn.Write(writeAndFirstCtx, websocket.MessageText, []byte(cfgMsg)); err != nil {
		if usedWarm {
			return nil, nil, true, fmt.Errorf("warm edge tts config write failed: %w", err)
		}
		return nil, nil, false, err
	}

	reqID := edgeRandomHex(16)
	escapedText := html.EscapeString(text)
	ssml := fmt.Sprintf(
		"<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='en-US'>"+
			"<voice name='%s'><prosody pitch='%s' rate='%s' volume='+0%%'>%s</prosody></voice></speak>",
		voice, pitch, rate, escapedText,
	)
	ssmlMsg := fmt.Sprintf(
		"X-RequestId:%s\r\nContent-Type:application/ssml+xml\r\nX-Timestamp:%sZ\r\nPath:ssml\r\n\r\n%s",
		reqID, tsStr, ssml,
	)
	if err := conn.Write(writeAndFirstCtx, websocket.MessageText, []byte(ssmlMsg)); err != nil {
		if usedWarm {
			return nil, nil, true, fmt.Errorf("warm edge tts conn write failed: %w", err)
		}
		return nil, nil, false, err
	}
	// Replenish one standby WS only after SSML write succeeded.
	s.PrewarmAsync()

	var audioBuf bytes.Buffer
	gotFirstFrame := false
	for {
		readCtx := attemptCtx
		if usedWarm && !gotFirstFrame {
			readCtx = writeAndFirstCtx
		}
		msgType, data, rerr := conn.Read(readCtx)
		if rerr != nil {
			if audioBuf.Len() > 0 && websocket.CloseStatus(rerr) == websocket.StatusNormalClosure {
				break
			}
			return nil, nil, usedWarm, rerr
		}
		if !gotFirstFrame {
			gotFirstFrame = true
			if cancelFirst != nil {
				cancelFirst()
				cancelFirst = nil
			}
		}
		if msgType == websocket.MessageText {
			hdrs := parseEdgeFrameHeaders(data, false)
			if hdrs["Path"] == "turn.end" {
				break
			}
		} else if msgType == websocket.MessageBinary {
			if len(data) < 2 {
				continue
			}
			hdrLen := int(binary.BigEndian.Uint16(data[:2]))
			if hdrLen+2 > len(data) {
				continue
			}
			hdrs := parseEdgeFrameHeaders(data[2:2+hdrLen], true)
			if hdrs["Path"] != "audio" {
				continue
			}
			payload := data[2+hdrLen:]
			if len(payload) == 0 {
				continue
			}
			if audioBuf.Len()+len(payload) > edgeTTSMaxAudioBytes {
				return nil, nil, usedWarm, errors.New("tts audio exceeded limit")
			}
			audioBuf.Write(payload)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if audioBuf.Len() == 0 {
		return nil, nil, usedWarm, errors.New("edge tts returned no audio")
	}
	return audioBuf.Bytes(), nil, usedWarm, nil
}

func parseEdgeFrameHeaders(raw []byte, headerOnly bool) map[string]string {
	out := make(map[string]string, 4)
	hdrBytes := raw
	if !headerOnly {
		if idx := bytes.Index(raw, []byte("\r\n\r\n")); idx >= 0 {
			hdrBytes = raw[:idx]
		}
	}
	for _, line := range bytes.Split(hdrBytes, []byte("\r\n")) {
		if len(line) == 0 {
			continue
		}
		k, v, ok := bytes.Cut(line, []byte(":"))
		if ok {
			out[strings.TrimSpace(string(k))] = strings.TrimSpace(string(v))
		}
	}
	return out
}

func edgeDateToString(t time.Time) string {
	utc := t.UTC()
	days := [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	months := [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	return fmt.Sprintf(
		"%s %s %02d %04d %02d:%02d:%02d GMT+0000 (Coordinated Universal Time)",
		days[utc.Weekday()],
		months[utc.Month()-1],
		utc.Day(),
		utc.Year(),
		utc.Hour(),
		utc.Minute(),
		utc.Second(),
	)
}

func edgeRandomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Edge Read Aloud Sec-MS-GEC v2 token generator (matches rany2/edge-tts >= 7.3.0) ---

const (
	edgeWinEpochSec = 11644473600.0
	edgeSToTicks    = 10_000_000.0
)

var (
	edgeSHA256Initial = [8]uint32{
		0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A,
		0x510E527F, 0x9B05688C, 0x1F83D9AB, 0x5BE0CD19,
	}
	edgeSHA256State = [8]uint32{
		0xFD9FBEA2, 0x91243CE7, 0xBE499094, 0xCD2E1E0A,
		0x6C006F49, 0x04BD35AB, 0xFEB0A7E4, 0x03EFFBD2,
	}
	edgeSHA256Schedule = [14]uint32{
		0xEB24BF9E, 0x1558691F, 0xA0C09EE2, 0x0CFA32BA,
		0xA622EE8C, 0xD1DD9491, 0xC0DD25A0, 0xF9E70AB6,
		0xF0C31573, 0x7058CE4E, 0x7188E606, 0x00E5AB33,
		0xD258B060, 0x72766564,
	}
	edgeSHA256RoundConstants = [64]uint32{
		0x428A2F98, 0x71374491, 0xB5C0FBCF, 0xE9B5DBA5,
		0x3956C25B, 0x59F111F1, 0x923F82A4, 0xAB1C5ED5,
		0xD807AA98, 0x12835B01, 0x243185BE, 0x550C7DC3,
		0x72BE5D74, 0x80DEB1FE, 0x9BDC06A7, 0xC19BF174,
		0xE49B69C1, 0xEFBE4786, 0x0FC19DC6, 0x240CA1CC,
		0x2DE92C6F, 0x4A7484AA, 0x5CB0A9DC, 0x76F988DA,
		0x983E5152, 0xA831C66D, 0xB00327C8, 0xBF597FC7,
		0xC6E00BF3, 0xD5A79147, 0x06CA6351, 0x14292967,
		0x27B70A85, 0x2E1B2138, 0x4D2C6DFC, 0x53380D13,
		0x650A7354, 0x766A0ABB, 0x81C2C92E, 0x92722C85,
		0xA2BFE8A1, 0xA81A664B, 0xC24B8B70, 0xC76C51A3,
		0xD192E819, 0xD6990624, 0xF40E3585, 0x106AA070,
		0x19A4C116, 0x1E376C08, 0x2748774C, 0x34B0BCB5,
		0x391C0CB3, 0x4ED8AA4A, 0x5B9CCA4F, 0x682E6FF3,
		0x748F82EE, 0x78A5636F, 0x84C87814, 0x8CC70208,
		0x90BEFFFA, 0xA4506CEB, 0xBEF9A3F7, 0xC67178F2,
	}
	edgeCS64Coefficients = [14][2]uint32{
		{0xE82E91B1, 0xB32700D0},
		{0x44DE24C6, 0x88DFF51D},
		{0x3BEB65BC, 0x29514038},
		{0xC89C5933, 0xB328CBDF},
		{0x8D1EC211, 0xD405B4D5},
		{0x314EF5D5, 0x26E55F3C},
		{0xE92491B1, 0x607801C6},
		{0xF0A5B9D5, 0x82B2C1FB},
		{0x06064CF3, 0xFA51A3DA},
		{0xDA79FA60, 0x207CC464},
		{0xBED20560, 0x3C3C74F3},
		{0x89F9C9F8, 0xD2D14B61},
		{0x35FA38C6, 0xBB04A2C1},
		{0xCB49E3C6, 0xC5626167},
	}
)

const (
	edgeSHA256Adjustment       uint32 = 0xC9DC06A7
	edgeSHA256Sigma0Adjustment uint32 = 0x059C0B80
	edgeSHA256Sigma1Adjustment uint32 = 0x000B92C0
	edgeCS64Factor             uint32 = 0x82893933
	edgeCS64Adjustment0        uint32 = 0xF2F90B1A
	edgeCS64Adjustment1        uint32 = 0x0B1A0000
)

func edgeSigma0(v uint32) uint32 {
	return bits.RotateLeft32(v, -7) ^ bits.RotateLeft32(v, -18) ^ (v >> 3)
}

func edgeSigma1(v uint32) uint32 {
	return bits.RotateLeft32(v, -17) ^ bits.RotateLeft32(v, -19) ^ (v >> 10)
}

func edgeSHA256Rounds(state [8]uint32, words *[64]uint32, firstRound int) [8]uint32 {
	a, b, c, d, e, f, g, h := state[0], state[1], state[2], state[3], state[4], state[5], state[6], state[7]
	for i := firstRound; i < 64; i++ {
		k := edgeSHA256RoundConstants[i]
		if firstRound == 14 && i == 14 {
			k = edgeSHA256Adjustment
		}
		s1 := bits.RotateLeft32(e, -6) ^ bits.RotateLeft32(e, -11) ^ bits.RotateLeft32(e, -25)
		ch := (e & f) ^ ((^e) & g)
		t1 := h + s1 + ch + k + words[i]
		s0 := bits.RotateLeft32(a, -2) ^ bits.RotateLeft32(a, -13) ^ bits.RotateLeft32(a, -22)
		maj := (a & b) ^ (a & c) ^ (b & c)
		t2 := s0 + maj
		h = g
		g = f
		f = e
		e = d + t1
		d = c
		c = b
		b = a
		a = t1 + t2
	}
	return [8]uint32{a, b, c, d, e, f, g, h}
}

func edgeExpandSHA256Schedule(words *[64]uint32, firstWord int) {
	for i := firstWord; i < 64; i++ {
		words[i] = edgeSigma1(words[i-2]) + words[i-7] + edgeSigma0(words[i-15]) + words[i-16]
	}
}

func edgeSHA256Init(first7 []byte) [8]uint32 {
	var words [64]uint32
	words[14] = uint32(first7[0])<<16 | uint32(first7[1])<<8 | uint32(first7[2])
	words[15] = binary.BigEndian.Uint32(first7[3:7])
	for i := 16; i < 30; i++ {
		v := edgeSHA256Schedule[i-16]
		if i-2 >= 14 {
			s1 := edgeSigma1(words[i-2])
			if i == 16 {
				s1 ^= edgeSHA256Sigma1Adjustment
			}
			v += s1
		}
		if i-7 >= 14 {
			v += words[i-7]
		}
		if i-15 >= 14 {
			s0 := edgeSigma0(words[i-15])
			if i == 29 {
				s0 ^= edgeSHA256Sigma0Adjustment
			}
			v += s0
		}
		words[i] = v
	}
	words[30] = edgeSigma1(words[28]) + words[23] + edgeSigma0(words[15]) + words[14] +
		edgeSHA256Adjustment - edgeSHA256RoundConstants[14]
	edgeExpandSHA256Schedule(&words, 31)
	working := edgeSHA256Rounds(edgeSHA256State, &words, 14)
	var out [8]uint32
	for i := 0; i < 8; i++ {
		out[i] = edgeSHA256Initial[i] + working[i]
	}
	return out
}

func edgeSHA256Digest(data []byte) [32]byte {
	totalLen := uint64(57 + len(data))
	padZero := int((55 - (totalLen % 64) + 64) % 64)
	padded := make([]byte, 0, len(data)-7+1+padZero+8)
	padded = append(padded, data[7:]...)
	padded = append(padded, 0x80)
	for i := 0; i < padZero; i++ {
		padded = append(padded, 0)
	}
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], totalLen*8)
	padded = append(padded, lenBuf[:]...)

	state := edgeSHA256Init(data[:7])
	for off := 0; off < len(padded); off += 64 {
		var words [64]uint32
		for i := 0; i < 16; i++ {
			words[i] = binary.BigEndian.Uint32(padded[off+i*4 : off+i*4+4])
		}
		edgeExpandSHA256Schedule(&words, 16)
		working := edgeSHA256Rounds(state, &words, 0)
		for i := 0; i < 8; i++ {
			state[i] += working[i]
		}
	}
	var out [32]byte
	for i := 0; i < 8; i++ {
		binary.BigEndian.PutUint32(out[i*4:i*4+4], state[i])
	}
	return out
}

func edgeWordsLE4Even(data []byte) []uint32 {
	rem := (4 - (len(data) % 4)) % 4
	padded := make([]byte, len(data)+rem)
	copy(padded, data)
	count := len(padded) / 4
	words := make([]uint32, count, count+1)
	for i := 0; i < count; i++ {
		words[i] = binary.LittleEndian.Uint32(padded[i*4 : i*4+4])
	}
	if len(words)%2 == 1 {
		words = append(words, 0)
	}
	return words
}

func edgeCS64Digest(data []byte, digest [32]byte) (uint32, uint32) {
	keyA := binary.LittleEndian.Uint32(digest[0:4]) | 1
	keyB := binary.LittleEndian.Uint32(digest[4:8]) | 1
	factors := [2]uint32{keyA * edgeCS64Factor, keyB * edgeCS64Factor}

	prefixed := make([]byte, 1+len(data))
	copy(prefixed[1:], data)
	extraWords := edgeWordsLE4Even(prefixed)

	terms := make([]uint32, 0, len(edgeCS64Coefficients)+len(extraWords))
	offsets := make([]uint32, 0, len(edgeCS64Coefficients)+len(extraWords))
	for i, c := range edgeCS64Coefficients {
		terms = append(terms, c[0]*factors[i%2])
		offsets = append(offsets, c[1])
	}
	for i, w := range extraWords {
		var term, offset uint32
		if i%2 == 0 {
			term = w * keyA
			offset = bits.RotateLeft32(w, 16) * 0xEF0569FB
		} else {
			term = w * keyB
			offset = bits.RotateLeft32(w, 16) * 0xC31713DB
		}
		if i == 0 {
			term += edgeCS64Adjustment0 * factors[0]
			offset += edgeCS64Adjustment1
		}
		terms = append(terms, term)
		offsets = append(offsets, offset)
	}

	var swapAcc, swapLast, state, acc uint32
	for i := 0; i < len(terms); i += 2 {
		x, y := terms[i], terms[i+1]
		t := bits.RotateLeft32(offsets[i]+x, 16)
		q := t * 0x76F50F34
		swapAcc += bits.RotateLeft32(q, 16)*0xC3EFEA97 + q

		t = bits.RotateLeft32(offsets[i+1]+y, 16)
		q = t * 0x1881CE3C
		swapLast = bits.RotateLeft32(q, 16)*0x35BD1EC9 + q
		swapAcc += swapLast

		state = state*keyA + x
		state = bits.RotateLeft32(state, 16) * 0xCF98B111
		state = bits.RotateLeft32(state, 16) * 0x87085B9F
		state = bits.RotateLeft32(state, 16) * 0x12CEB96D
		state = bits.RotateLeft32(state, 16) * 0x257E1D83
		acc += state

		t = state*keyB + y
		t = bits.RotateLeft32(t, 16) * 0xA27416F5
		t = bits.RotateLeft32(t, 16) * 0xD38396FF
		state = bits.RotateLeft32(bits.RotateLeft32(t, 16)*0x7C932B89, 16) * 0xBFA49F69
		acc += state
	}
	return swapLast ^ state, swapAcc ^ acc
}

func generateEdgeSecMSGECv2(unixTimestamp float64) string {
	ticks := unixTimestamp + edgeWinEpochSec
	ticks -= math.Mod(ticks, 300.0)
	ticks *= edgeSToTicks
	input := []byte(fmt.Sprintf("%.0f%s", ticks, edgeTTSTrustedClientToken))
	digest := edgeSHA256Digest(input)
	c0, c1 := edgeCS64Digest(input, digest)
	var csBuf [8]byte
	binary.LittleEndian.PutUint32(csBuf[0:4], c0)
	binary.LittleEndian.PutUint32(csBuf[4:8], c1)
	return strings.ToUpper(hex.EncodeToString(csBuf[:])) + "-" + strings.ToUpper(hex.EncodeToString(digest[:]))
}
