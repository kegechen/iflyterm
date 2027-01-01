package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	voicePerfHeaderTraceID     = "X-Voice-Trace-Id"
	voicePerfHeaderTurnID      = "X-Voice-Turn-Id"
	voicePerfMaxMemoryRecords  = 1000
	voicePerfMaxPersistRecords = 1000
	voicePerfMaxFileBytes      = 4 * 1024 * 1024 // 4 MiB
	voicePerfMaxReportBody     = 32 * 1024       // 32 KiB per single turn report
	voicePerfMaxDurationMs     = 3_600_000       // 1 hour hard cap per stage duration
	voicePerfMaxCount          = 1_000_000       // hard cap for counters / char counts
	voicePerfMaxBytes          = 100 * 1024 * 1024
	voicePerfMaxClockSkewMs    = 10 * 60 * 1000  // +-10 minutes skew clamp for client timestamps
	voicePerfReportRateLimit   = 60              // max client reports per minute
	voicePerfReportRateWindow  = time.Minute
	voicePerfWriteQueueSize    = 256
)

var (
	reVoicePerfSafeID       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	errVoicePerfRateLimited = errors.New("voice perf report rate limit exceeded")
)

type voicePerfConfigFile struct {
	Enabled   bool   `json:"enabled"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// voiceClientPerf captures privacy-safe Android end-to-end voice turn timings (zero raw audio / user text).
type voiceClientPerf struct {
	AudioRoute          string             `json:"audio_route,omitempty"`
	CaptureStartMs      int64              `json:"capture_start_ms,omitempty"`
	CaptureEndMs        int64              `json:"capture_end_ms,omitempty"`
	CaptureDurationMs   int64              `json:"capture_duration_ms,omitempty"`
	EouWaitMs           int64              `json:"eou_wait_ms,omitempty"`
	AsrStartMs          int64              `json:"asr_start_ms,omitempty"`
	AsrEndMs            int64              `json:"asr_end_ms,omitempty"`
	AsrDurationMs       int64              `json:"asr_duration_ms,omitempty"`
	AsrFinalizeMs       int64              `json:"asr_finalize_ms,omitempty"`
	AsrChars            int                `json:"asr_chars,omitempty"`
	NetReqStartMs       int64              `json:"net_req_start_ms,omitempty"`
	NetFirstByteMs      int64              `json:"net_first_byte_ms,omitempty"`
	NetFirstDeltaMs     int64              `json:"net_first_delta_ms,omitempty"`
	NetDoneMs           int64              `json:"net_done_ms,omitempty"`
	NetTtfbMs           int64              `json:"net_ttfb_ms,omitempty"`
	NetTotalMs          int64              `json:"net_total_ms,omitempty"`
	DeferredToPush      bool               `json:"deferred_to_push,omitempty"`
	PushReceivedMs      int64              `json:"push_received_ms,omitempty"`
	MainReplyWaitMs     int64              `json:"main_reply_wait_ms,omitempty"`
	TtsSynthStartMs     int64              `json:"tts_synth_start_ms,omitempty"`
	TtsFirstSynthEndMs  int64              `json:"tts_first_synth_end_ms,omitempty"`
	TtsSynthEndMs       int64              `json:"tts_synth_end_ms,omitempty"`
	TtsFirstSynthMs     int64              `json:"tts_first_synth_ms,omitempty"`
	TtsTotalSynthMs     int64              `json:"tts_total_synth_ms,omitempty"`
	TtsProvider         string             `json:"tts_provider,omitempty"`
	TtsSentenceCount    int                `json:"tts_sentence_count,omitempty"`
	TtsAudioBytes       int                `json:"tts_audio_bytes,omitempty"`
	TtsFirstFallback    bool               `json:"tts_first_fallback,omitempty"`
	PlayPrepMs          int64              `json:"play_prep_ms,omitempty"`
	PlayStartMs         int64              `json:"play_start_ms,omitempty"`
	PlayEndMs           int64              `json:"play_end_ms,omitempty"`
	PlayDurationMs      int64              `json:"play_duration_ms,omitempty"`
	TtfaFromCommitMs    int64              `json:"ttfa_from_commit_ms,omitempty"`
	TtfaFromSpeechEndMs int64              `json:"ttfa_from_speech_end_ms,omitempty"`
	ClientTotalMs       int64              `json:"client_total_ms,omitempty"`
	ResponseTotalMs     int64              `json:"response_total_ms,omitempty"`
	ReplyChars          int                `json:"reply_chars,omitempty"`
	BargeInTriggerMs    int64              `json:"barge_in_trigger_ms,omitempty"`
	StageRatios         map[string]float64 `json:"stage_ratios,omitempty"`
	Status              string             `json:"status,omitempty"`
	ErrorStage          string             `json:"error_stage,omitempty"`
	ErrorKind           string             `json:"error_kind,omitempty"`
}

// voiceServerPerf captures PC server-side breakdown across /api/voice/chat, /api/voice/events, and /api/voice/tts.
type voiceServerPerf struct {
	ReqReceivedMs        int64  `json:"req_received_ms,omitempty"`
	AuthMs               int64  `json:"auth_ms,omitempty"`
	RouteMs              int64  `json:"route_ms,omitempty"`
	HasSnapshot          bool   `json:"has_snapshot,omitempty"`
	SnapshotMs           int64  `json:"snapshot_ms,omitempty"`
	ToolExecMs           int64  `json:"tool_exec_ms,omitempty"`
	UpstreamStartMs      int64  `json:"upstream_start_ms,omitempty"`
	UpstreamEndMs        int64  `json:"upstream_end_ms,omitempty"`
	UpstreamMs           int64  `json:"upstream_ms,omitempty"`
	FirstTokenMs         int64  `json:"first_token_ms,omitempty"`
	UpstreamFirstTokenMs int64  `json:"upstream_first_token_ms,omitempty"`
	StreamDoneMs         int64  `json:"stream_done_ms,omitempty"`
	RespEndMs            int64  `json:"resp_end_ms,omitempty"`
	ServerTotalMs        int64  `json:"server_total_ms,omitempty"`
	ToolCallsCount       int    `json:"tool_calls_count,omitempty"`
	FallbackCount        int    `json:"fallback_count,omitempty"`
	DeferredToPush       bool   `json:"deferred_to_push,omitempty"`
	ReplyChars           int      `json:"reply_chars,omitempty"`
	ReasoningChars       int      `json:"reasoning_chars,omitempty"`
	PromptTokens         int      `json:"prompt_tokens,omitempty"`
	CompletionTokens     int      `json:"completion_tokens,omitempty"`
	CachedTokens         int      `json:"cached_tokens,omitempty"`
	ToolNames            []string `json:"tool_names,omitempty"`
	ToolMode             string   `json:"tool_mode,omitempty"`
	FinishReason         string   `json:"finish_reason,omitempty"`
	ThinkingStrategy     string   `json:"thinking_strategy,omitempty"`
	MainSessionWaitMs    int64    `json:"main_session_wait_ms,omitempty"`
	SummaryLlmMs         int64  `json:"summary_llm_ms,omitempty"`
	PushSentMs           int64  `json:"push_sent_ms,omitempty"`
	TtsCalls             int    `json:"tts_calls,omitempty"`
	TtsFirstMs           int64  `json:"tts_first_ms,omitempty"`
	TtsTotalMs           int64  `json:"tts_total_ms,omitempty"`
	TtsBytes             int    `json:"tts_bytes,omitempty"`
	TtsErrors            int    `json:"tts_errors,omitempty"`
	ErrorStage           string `json:"error_stage,omitempty"`
	ErrorKind            string `json:"error_kind,omitempty"`
}

// voicePerfRecord merges Android client timings and PC server timings under one trace_id.
type voicePerfRecord struct {
	TraceID        string           `json:"trace_id"`
	TurnID         string           `json:"turn_id,omitempty"`
	VoiceSessionID string           `json:"voice_session_id,omitempty"`
	CreatedAtMs    int64            `json:"created_at_ms"`
	UpdatedAtMs    int64            `json:"updated_at_ms"`
	EngineMode     string           `json:"engine_mode,omitempty"`
	Model          string           `json:"model,omitempty"`
	RouteSource    string           `json:"route_source,omitempty"`
	Status         string           `json:"status,omitempty"`
	ErrorStage     string           `json:"error_stage,omitempty"`
	ErrorKind      string           `json:"error_kind,omitempty"`
	Device         string           `json:"device,omitempty"`
	AppVersion     string           `json:"app_version,omitempty"`
	Client         *voiceClientPerf `json:"client,omitempty"`
	Server         *voiceServerPerf `json:"server,omitempty"`
}

type voicePerfStageStat struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	Count int     `json:"count"`
	AvgMs float64 `json:"avg_ms"`
	P50Ms int64   `json:"p50_ms"`
	P90Ms int64   `json:"p90_ms"`
	P95Ms int64   `json:"p95_ms"`
	MaxMs int64   `json:"max_ms"`
}

type voicePerfBottleneck struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	AvgMs float64 `json:"avg_ms"`
	P90Ms int64   `json:"p90_ms"`
}

type voicePerfQueryOpts struct {
	TraceID    string
	Since      time.Time
	Until      time.Time
	EngineMode string
	Limit      int
}

type voicePerfAnalysis struct {
	Enabled      bool                   `json:"enabled"`
	TotalMatched int                    `json:"total_matched"`
	ErrorCount   int                    `json:"error_count"`
	ErrorByStage map[string]int         `json:"error_by_stage,omitempty"`
	Stages       []voicePerfStageStat   `json:"stages"`
	Bottlenecks  []voicePerfBottleneck  `json:"bottlenecks,omitempty"`
	SummaryText  string                 `json:"summary_text"`
	Traces       []voicePerfRecord      `json:"traces"`
}

type voicePerfWriteOp struct {
	gen             uint64
	rec             *voicePerfRecord
	compactSnapshot []voicePerfRecord
	flushDone       chan struct{}
}

// voicePerfStore manages toggleable voice E2E performance tracing, merging client + server records
// by trace_id and persisting sanitized JSONL records inside stateRootDir() (mode 0600).
// Disk persistence runs on a single bounded background writer decoupled from s.mu so hot chat/TTS
// paths never block on filesystem I/O.
type voicePerfStore struct {
	dir     string
	enabled atomic.Bool

	mu          sync.Mutex
	loaded      bool
	byTrace     map[string]*voicePerfRecord
	order       []string
	reportTimes []time.Time

	ioMu        sync.Mutex
	appendCount int
	writeGen    atomic.Uint64
	writerOnce  sync.Once
	writeCh     chan voicePerfWriteOp
}

func newVoicePerfStore(dir string) *voicePerfStore {
	if strings.TrimSpace(dir) == "" {
		dir = stateRootDir()
	}
	s := &voicePerfStore{
		dir:     dir,
		byTrace: make(map[string]*voicePerfRecord),
	}
	s.loadConfigLocked()
	// Lazy load JSONL: when enabled==false, startup performs zero trace-file disk reads.
	return s
}

func (s *voicePerfStore) ensureWriterStarted() {
	s.writerOnce.Do(func() {
		ch := make(chan voicePerfWriteOp, voicePerfWriteQueueSize)
		s.mu.Lock()
		s.writeCh = ch
		s.mu.Unlock()
		go s.runWriterLoop(ch)
	})
}

func (s *voicePerfStore) runWriterLoop(ch chan voicePerfWriteOp) {
	for op := range ch {
		if op.flushDone != nil {
			close(op.flushDone)
			continue
		}
		if op.gen != s.writeGen.Load() {
			continue
		}
		if len(op.compactSnapshot) > 0 {
			s.ioMu.Lock()
			if op.gen == s.writeGen.Load() {
				s.compactSnapshotIO(op.compactSnapshot)
			}
			s.ioMu.Unlock()
			continue
		}
		if op.rec != nil {
			needCompact := false
			s.ioMu.Lock()
			if op.gen == s.writeGen.Load() {
				needCompact = s.appendRecordIO(*op.rec)
			}
			s.ioMu.Unlock()
			if needCompact && op.gen == s.writeGen.Load() {
				snap := s.snapshotForCompact()
				if len(snap) > 0 {
					s.ioMu.Lock()
					if op.gen == s.writeGen.Load() {
						s.compactSnapshotIO(snap)
					}
					s.ioMu.Unlock()
				}
			}
		}
	}
}

func (s *voicePerfStore) enqueueRecord(rec voicePerfRecord, gen uint64) {
	if s == nil {
		return
	}
	s.ensureWriterStarted()
	s.mu.Lock()
	ch := s.writeCh
	s.mu.Unlock()
	if ch == nil {
		return
	}
	cp := rec
	op := voicePerfWriteOp{
		gen: gen,
		rec: &cp,
	}
	select {
	case ch <- op:
	default:
		// Bounded queue saturated under burst load: drop disk append to protect hot voice path.
	}
}

func (s *voicePerfStore) enqueueCompact(snap []voicePerfRecord, gen uint64) {
	if s == nil || len(snap) == 0 {
		return
	}
	s.ensureWriterStarted()
	s.mu.Lock()
	ch := s.writeCh
	s.mu.Unlock()
	if ch == nil {
		return
	}
	op := voicePerfWriteOp{
		gen:             gen,
		compactSnapshot: snap,
	}
	select {
	case ch <- op:
	default:
	}
}

// Flush blocks until all previously enqueued async JSONL writes have completed on disk.
func (s *voicePerfStore) Flush() {
	if s == nil {
		return
	}
	s.mu.Lock()
	ch := s.writeCh
	s.mu.Unlock()
	if ch == nil {
		return
	}
	done := make(chan struct{})
	ch <- voicePerfWriteOp{flushDone: done}
	<-done
}

func (s *voicePerfStore) snapshotForCompact() []voicePerfRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotForCompactLocked()
}

func (s *voicePerfStore) snapshotForCompactLocked() []voicePerfRecord {
	if len(s.order) == 0 {
		return nil
	}
	start := 0
	if len(s.order) > voicePerfMaxPersistRecords {
		start = len(s.order) - voicePerfMaxPersistRecords
	}
	out := make([]voicePerfRecord, 0, len(s.order)-start)
	for _, tid := range s.order[start:] {
		if rec, ok := s.byTrace[tid]; ok {
			out = append(out, cloneVoicePerfRecord(rec))
		}
	}
	return out
}

func writeAtomicTempFile(dir, targetPath, pattern string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := renameWithRetry(tmpName, targetPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (s *voicePerfStore) configPath() string {
	return filepath.Join(s.dir, "voice-perf-config.json")
}

func (s *voicePerfStore) traceLogPath() string {
	return filepath.Join(s.dir, "voice-perf-traces.jsonl")
}

// IsEnabled is an atomic lock-free check so disabled mode incurs near-zero overhead.
func (s *voicePerfStore) IsEnabled() bool {
	return s != nil && s.enabled.Load()
}

// ShouldTrace returns true only when tracing is enabled AND traceID is a valid safe identifier.
func (s *voicePerfStore) ShouldTrace(traceID string) bool {
	return s != nil && s.enabled.Load() && sanitizeVoicePerfID(traceID) != ""
}

func (s *voicePerfStore) SetEnabled(on bool) error {
	if s == nil {
		return nil
	}
	s.enabled.Store(on)
	cfg := voicePerfConfigFile{
		Enabled:   on,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	s.ioMu.Lock()
	err = writeAtomicTempFile(s.dir, s.configPath(), "voice-perf-cfg-*.tmp", raw)
	s.ioMu.Unlock()
	return err
}

func (s *voicePerfStore) loadConfigLocked() {
	envVal := strings.TrimSpace(strings.ToLower(os.Getenv("IFLYTERM_VOICE_PERF")))
	if envVal == "1" || envVal == "true" || envVal == "on" {
		s.enabled.Store(true)
		return
	}
	if envVal == "0" || envVal == "false" || envVal == "off" {
		s.enabled.Store(false)
		return
	}
	raw, err := os.ReadFile(s.configPath())
	if err != nil {
		return
	}
	var cfg voicePerfConfigFile
	if json.Unmarshal(raw, &cfg) == nil {
		s.enabled.Store(cfg.Enabled)
	}
}

func (s *voicePerfStore) ensureLoadedLocked() []voicePerfRecord {
	if s.loaded {
		return nil
	}
	s.loaded = true
	f, err := os.Open(s.traceLogPath())
	if err != nil {
		return nil
	}
	var fileSize int64
	if fi, serr := f.Stat(); serr == nil {
		fileSize = fi.Size()
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	rawLines := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		rawLines++
		var rec voicePerfRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		tid := sanitizeVoicePerfID(rec.TraceID)
		if tid == "" {
			continue
		}
		rec.TraceID = tid
		clampVoicePerfRecordValues(&rec)
		s.upsertInMemoryLocked(&rec)
	}
	_ = f.Close()
	if fileSize > voicePerfMaxFileBytes || rawLines > voicePerfMaxPersistRecords*2 {
		return s.snapshotForCompactLocked()
	}
	return nil
}

func (s *voicePerfStore) allowClientReportLocked(now time.Time) bool {
	cutoff := now.Add(-voicePerfReportRateWindow)
	kept := s.reportTimes[:0]
	for _, ts := range s.reportTimes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	s.reportTimes = kept
	if len(s.reportTimes) >= voicePerfReportRateLimit {
		return false
	}
	s.reportTimes = append(s.reportTimes, now)
	return true
}

func sanitizeVoicePerfID(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 64 {
		return ""
	}
	if !reVoicePerfSafeID.MatchString(v) {
		return ""
	}
	return v
}

func sanitizeVoicePerfTag(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = scrubSensitiveTokens(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, maxRunes)
}

func clampDurationMs(v int64) int64 {
	if v < 0 {
		return 0
	}
	if v > voicePerfMaxDurationMs {
		return voicePerfMaxDurationMs
	}
	return v
}

func clampCountInt(v, max int) int {
	if v < 0 {
		return 0
	}
	if v > max {
		return max
	}
	return v
}

func clampClientTimestampMs(v, nowMs int64) int64 {
	if v <= 0 {
		return 0
	}
	if v < nowMs-voicePerfMaxClockSkewMs || v > nowMs+voicePerfMaxClockSkewMs {
		return nowMs
	}
	return v
}

func clampVoicePerfRecordValues(rec *voicePerfRecord) {
	if rec == nil {
		return
	}
	if rec.Client != nil {
		c := rec.Client
		c.CaptureDurationMs = clampDurationMs(c.CaptureDurationMs)
		c.EouWaitMs = clampDurationMs(c.EouWaitMs)
		c.AsrDurationMs = clampDurationMs(c.AsrDurationMs)
		c.AsrFinalizeMs = clampDurationMs(c.AsrFinalizeMs)
		c.AsrChars = clampCountInt(c.AsrChars, voicePerfMaxCount)
		c.NetTtfbMs = clampDurationMs(c.NetTtfbMs)
		c.NetTotalMs = clampDurationMs(c.NetTotalMs)
		c.MainReplyWaitMs = clampDurationMs(c.MainReplyWaitMs)
		c.TtsFirstSynthMs = clampDurationMs(c.TtsFirstSynthMs)
		c.TtsTotalSynthMs = clampDurationMs(c.TtsTotalSynthMs)
		c.TtsSentenceCount = clampCountInt(c.TtsSentenceCount, voicePerfMaxCount)
		c.TtsAudioBytes = clampCountInt(c.TtsAudioBytes, voicePerfMaxBytes)
		c.PlayPrepMs = clampDurationMs(c.PlayPrepMs)
		c.PlayDurationMs = clampDurationMs(c.PlayDurationMs)
		c.TtfaFromCommitMs = clampDurationMs(c.TtfaFromCommitMs)
		c.TtfaFromSpeechEndMs = clampDurationMs(c.TtfaFromSpeechEndMs)
		c.ClientTotalMs = clampDurationMs(c.ClientTotalMs)
		c.ResponseTotalMs = clampDurationMs(c.ResponseTotalMs)
		c.ReplyChars = clampCountInt(c.ReplyChars, voicePerfMaxCount)
		c.BargeInTriggerMs = clampDurationMs(c.BargeInTriggerMs)
	}
	if rec.Server != nil {
		sv := rec.Server
		sv.AuthMs = clampDurationMs(sv.AuthMs)
		sv.RouteMs = clampDurationMs(sv.RouteMs)
		sv.SnapshotMs = clampDurationMs(sv.SnapshotMs)
		sv.ToolExecMs = clampDurationMs(sv.ToolExecMs)
		sv.UpstreamMs = clampDurationMs(sv.UpstreamMs)
		sv.FirstTokenMs = clampDurationMs(sv.FirstTokenMs)
		sv.UpstreamFirstTokenMs = clampDurationMs(sv.UpstreamFirstTokenMs)
		sv.StreamDoneMs = clampDurationMs(sv.StreamDoneMs)
		sv.ServerTotalMs = clampDurationMs(sv.ServerTotalMs)
		sv.MainSessionWaitMs = clampDurationMs(sv.MainSessionWaitMs)
		sv.SummaryLlmMs = clampDurationMs(sv.SummaryLlmMs)
		sv.TtsFirstMs = clampDurationMs(sv.TtsFirstMs)
		sv.TtsTotalMs = clampDurationMs(sv.TtsTotalMs)
		sv.ToolCallsCount = clampCountInt(sv.ToolCallsCount, voicePerfMaxCount)
		sv.FallbackCount = clampCountInt(sv.FallbackCount, voicePerfMaxCount)
		sv.ReplyChars = clampCountInt(sv.ReplyChars, voicePerfMaxCount)
		sv.ReasoningChars = clampCountInt(sv.ReasoningChars, voicePerfMaxCount)
		sv.PromptTokens = clampCountInt(sv.PromptTokens, voicePerfMaxCount)
		sv.CompletionTokens = clampCountInt(sv.CompletionTokens, voicePerfMaxCount)
		sv.CachedTokens = clampCountInt(sv.CachedTokens, voicePerfMaxCount)
		sv.ToolMode = sanitizeVoicePerfTag(sv.ToolMode, 24)
		sv.FinishReason = sanitizeVoicePerfTag(sv.FinishReason, 32)
		sv.ThinkingStrategy = sanitizeVoicePerfTag(sv.ThinkingStrategy, 48)
		if len(sv.ToolNames) > 0 {
			maxNames := 16
			cleanNames := make([]string, 0, minInt(len(sv.ToolNames), maxNames))
			for _, tn := range sv.ToolNames {
				if ct := sanitizeVoicePerfTag(tn, 64); ct != "" {
					cleanNames = append(cleanNames, ct)
					if len(cleanNames) >= maxNames {
						break
					}
				}
			}
			sv.ToolNames = cleanNames
		}
		sv.TtsCalls = clampCountInt(sv.TtsCalls, voicePerfMaxCount)
		sv.TtsBytes = clampCountInt(sv.TtsBytes, voicePerfMaxBytes)
		sv.TtsErrors = clampCountInt(sv.TtsErrors, voicePerfMaxCount)
	}
}

func extractVoiceTraceIDFromRequest(r *http.Request, bodyTraceID, bodyTurnID string) string {
	if id := sanitizeVoicePerfID(bodyTraceID); id != "" {
		return id
	}
	if r != nil {
		if id := sanitizeVoicePerfID(r.Header.Get(voicePerfHeaderTraceID)); id != "" {
			return id
		}
	}
	if id := sanitizeVoicePerfID(bodyTurnID); id != "" {
		return id
	}
	return ""
}

// voiceServerSpan is a lightweight thread-safe per-request server tracer; every method is a nil-safe no-op when disabled.
type voiceServerSpan struct {
	mu             sync.Mutex
	store          *voicePerfStore
	traceID        string
	turnID         string
	voiceSessionID string
	engineMode     string
	model          string
	routeSource    string

	startedAt          time.Time
	reqReceivedMs      int64
	authEndAt          time.Time
	routeEndAt         time.Time
	hasSnapshot        bool
	snapshotMs         int64
	toolExecMs         int64
	upstreamStartAt    time.Time
	curUpstreamStartAt time.Time
	upstreamEndAt      time.Time
	upstreamAccumMs    int64
	firstTokenAt       time.Time
	streamDoneAt    time.Time
	toolCallsCount  int
	fallbackCount   int
	deferredToPush  bool
	replyChars       int
	reasoningChars   int
	promptTokens     int
	completionTokens int
	cachedTokens     int
	toolNames        []string
	toolMode         string
	finishReason     string
	thinkingStrategy string
	errorStage       string
	errorKind        string
	skipPersist     bool
	flushed         bool
}

func (s *voicePerfStore) StartServerSpan(traceID, turnID, voiceSessionID string, reqStart time.Time) *voiceServerSpan {
	if s == nil || !s.enabled.Load() {
		return nil
	}
	tid := sanitizeVoicePerfID(traceID)
	if tid == "" {
		return nil
	}
	if reqStart.IsZero() {
		reqStart = time.Now()
	}
	return &voiceServerSpan{
		store:          s,
		traceID:        tid,
		turnID:         sanitizeVoicePerfID(turnID),
		voiceSessionID: sanitizeVoiceSessionID(voiceSessionID),
		startedAt:      reqStart,
		reqReceivedMs:  reqStart.UnixMilli(),
	}
}

func (sp *voiceServerSpan) SetIdentity(traceID, turnID, voiceSessionID string) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if tid := sanitizeVoicePerfID(traceID); tid != "" {
		sp.traceID = tid
	}
	if id := sanitizeVoicePerfID(turnID); id != "" {
		sp.turnID = id
	}
	if strings.TrimSpace(voiceSessionID) != "" {
		sp.voiceSessionID = sanitizeVoiceSessionID(voiceSessionID)
	}
}

func (sp *voiceServerSpan) SetAuthEndAt(t time.Time) {
	if sp == nil || t.IsZero() {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.authEndAt.IsZero() {
		sp.authEndAt = t
	}
}

func (sp *voiceServerSpan) MarkAuthDone() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.authEndAt.IsZero() {
		sp.authEndAt = time.Now()
	}
}

func (sp *voiceServerSpan) MarkRouteDone(engineMode, model, routeSource string) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routeEndAt.IsZero() {
		sp.routeEndAt = time.Now()
	}
	if engineMode != "" {
		sp.engineMode = sanitizeVoicePerfTag(engineMode, 32)
	}
	if model != "" {
		sp.model = sanitizeVoicePerfTag(model, 64)
	}
	if routeSource != "" {
		sp.routeSource = sanitizeVoicePerfTag(routeSource, 32)
	}
}

func (sp *voiceServerSpan) RecordSnapshotDuration(d time.Duration) {
	if sp == nil || d < 0 {
		return
	}
	sp.mu.Lock()
	sp.hasSnapshot = true
	sp.snapshotMs += d.Milliseconds()
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) RecordToolExecDuration(d time.Duration) {
	if sp == nil || d < 0 {
		return
	}
	sp.mu.Lock()
	sp.toolExecMs += d.Milliseconds()
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) MarkUpstreamStart() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := time.Now()
	if sp.upstreamStartAt.IsZero() {
		sp.upstreamStartAt = now
	}
	if sp.curUpstreamStartAt.IsZero() {
		sp.curUpstreamStartAt = now
	}
}

func (sp *voiceServerSpan) MarkFirstToken() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.firstTokenAt.IsZero() {
		sp.firstTokenAt = time.Now()
	}
}

func (sp *voiceServerSpan) MarkUpstreamEnd() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := time.Now()
	sp.upstreamEndAt = now
	if !sp.curUpstreamStartAt.IsZero() {
		if d := now.Sub(sp.curUpstreamStartAt).Milliseconds(); d > 0 {
			sp.upstreamAccumMs += d
		}
		sp.curUpstreamStartAt = time.Time{}
	}
}

func (sp *voiceServerSpan) MarkStreamDone(replyChars int) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.streamDoneAt = time.Now()
	if replyChars > 0 {
		sp.replyChars = clampCountInt(replyChars, voicePerfMaxCount)
	}
}

func (sp *voiceServerSpan) AddReasoningChars(n int) {
	if sp == nil || n <= 0 {
		return
	}
	sp.mu.Lock()
	sp.reasoningChars = clampCountInt(sp.reasoningChars+n, voicePerfMaxCount)
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) AddUsage(promptTokens, completionTokens, cachedTokens int) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	if promptTokens > 0 {
		sp.promptTokens = clampCountInt(sp.promptTokens+promptTokens, voicePerfMaxCount)
	}
	if completionTokens > 0 {
		sp.completionTokens = clampCountInt(sp.completionTokens+completionTokens, voicePerfMaxCount)
	}
	if cachedTokens > 0 {
		sp.cachedTokens = clampCountInt(sp.cachedTokens+cachedTokens, voicePerfMaxCount)
	}
	sp.mu.Unlock()
}

func isVoiceTruncationFinishReason(r string) bool {
	return r == "length" || r == "max_tokens"
}

func (sp *voiceServerSpan) SetFinishReason(reason string) {
	if sp == nil {
		return
	}
	r := sanitizeVoicePerfTag(reason, 32)
	if r == "" {
		return
	}
	sp.mu.Lock()
	// Always preserve truncation signal ("length" / Anthropic "max_tokens") if any step in the turn hit the token cap.
	if isVoiceTruncationFinishReason(r) || !isVoiceTruncationFinishReason(sp.finishReason) {
		sp.finishReason = r
	}
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) SetThinkingStrategy(strat string) {
	if sp == nil {
		return
	}
	s := sanitizeVoicePerfTag(strat, 48)
	if s == "" {
		return
	}
	sp.mu.Lock()
	sp.thinkingStrategy = s
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) SetToolMode(mode string) {
	if sp == nil {
		return
	}
	m := sanitizeVoicePerfTag(mode, 24)
	if m == "" {
		return
	}
	sp.mu.Lock()
	sp.toolMode = m
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) RecordToolName(name string) {
	if sp == nil {
		return
	}
	tn := sanitizeVoicePerfTag(name, 64)
	if tn == "" {
		return
	}
	sp.mu.Lock()
	if len(sp.toolNames) < 16 {
		sp.toolNames = append(sp.toolNames, tn)
	}
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) IncToolCall() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.toolCallsCount++
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) IncFallback() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.fallbackCount++
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) MarkDeferredToPush() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.deferredToPush = true
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) MarkError(stage, kind string) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.errorStage == "" {
		sp.errorStage = sanitizeVoicePerfTag(stage, 32)
	}
	if sp.errorKind == "" {
		sp.errorKind = sanitizeVoicePerfTag(kind, 64)
	}
}

// MarkCacheReplay prevents a turnCache replay from overwriting the original turn's real timings.
func (sp *voiceServerSpan) MarkCacheReplay() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.skipPersist = true
	sp.mu.Unlock()
}

func (sp *voiceServerSpan) Finish() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	if sp.flushed || sp.skipPersist || sp.store == nil || sp.traceID == "" {
		sp.flushed = true
		sp.mu.Unlock()
		return
	}
	sp.flushed = true
	now := time.Now()
	var toolNamesCopy []string
	if len(sp.toolNames) > 0 {
		toolNamesCopy = append([]string(nil), sp.toolNames...)
	}
	srv := &voiceServerPerf{
		ReqReceivedMs:    sp.reqReceivedMs,
		RespEndMs:        now.UnixMilli(),
		HasSnapshot:      sp.hasSnapshot,
		SnapshotMs:       clampDurationMs(sp.snapshotMs),
		ToolExecMs:       clampDurationMs(sp.toolExecMs),
		ServerTotalMs:    clampDurationMs(now.Sub(sp.startedAt).Milliseconds()),
		ToolCallsCount:   clampCountInt(sp.toolCallsCount, voicePerfMaxCount),
		FallbackCount:    clampCountInt(sp.fallbackCount, voicePerfMaxCount),
		DeferredToPush:   sp.deferredToPush,
		ReplyChars:       clampCountInt(sp.replyChars, voicePerfMaxCount),
		ReasoningChars:   clampCountInt(sp.reasoningChars, voicePerfMaxCount),
		PromptTokens:     clampCountInt(sp.promptTokens, voicePerfMaxCount),
		CompletionTokens: clampCountInt(sp.completionTokens, voicePerfMaxCount),
		CachedTokens:     clampCountInt(sp.cachedTokens, voicePerfMaxCount),
		ToolNames:        toolNamesCopy,
		ToolMode:         sp.toolMode,
		FinishReason:     sp.finishReason,
		ThinkingStrategy: sp.thinkingStrategy,
		ErrorStage:       sp.errorStage,
		ErrorKind:        sp.errorKind,
	}
	if !sp.authEndAt.IsZero() {
		srv.AuthMs = clampDurationMs(sp.authEndAt.Sub(sp.startedAt).Milliseconds())
	}
	if !sp.routeEndAt.IsZero() {
		base := sp.startedAt
		if !sp.authEndAt.IsZero() {
			base = sp.authEndAt
		}
		srv.RouteMs = clampDurationMs(sp.routeEndAt.Sub(base).Milliseconds())
	}
	if !sp.upstreamStartAt.IsZero() {
		srv.UpstreamStartMs = sp.upstreamStartAt.UnixMilli()
		end := sp.upstreamEndAt
		if end.IsZero() {
			end = now
		}
		srv.UpstreamEndMs = end.UnixMilli()
		accum := sp.upstreamAccumMs
		if !sp.curUpstreamStartAt.IsZero() {
			if d := now.Sub(sp.curUpstreamStartAt).Milliseconds(); d > 0 {
				accum += d
			}
		}
		srv.UpstreamMs = clampDurationMs(accum)
	}
	if !sp.firstTokenAt.IsZero() {
		srv.FirstTokenMs = clampDurationMs(sp.firstTokenAt.Sub(sp.startedAt).Milliseconds())
		if !sp.upstreamStartAt.IsZero() && !sp.firstTokenAt.Before(sp.upstreamStartAt) {
			srv.UpstreamFirstTokenMs = clampDurationMs(sp.firstTokenAt.Sub(sp.upstreamStartAt).Milliseconds())
		}
	}
	if !sp.streamDoneAt.IsZero() {
		srv.StreamDoneMs = clampDurationMs(sp.streamDoneAt.Sub(sp.startedAt).Milliseconds())
	}
	status := "ok"
	if sp.errorStage != "" || sp.errorKind != "" {
		if strings.Contains(strings.ToLower(sp.errorKind), "timeout") {
			status = "timeout"
		} else {
			status = "error"
		}
	}
	rec := voicePerfRecord{
		TraceID:        sp.traceID,
		TurnID:         sp.turnID,
		VoiceSessionID: sp.voiceSessionID,
		EngineMode:     sp.engineMode,
		Model:          sp.model,
		RouteSource:    sp.routeSource,
		Status:         status,
		ErrorStage:     sp.errorStage,
		ErrorKind:      sp.errorKind,
		Server:         srv,
	}
	store := sp.store
	sp.mu.Unlock()
	store.RecordServerChat(rec)
}

func (s *voicePerfStore) RecordServerChat(in voicePerfRecord) {
	if s == nil || !s.enabled.Load() {
		return
	}
	tid := sanitizeVoicePerfID(in.TraceID)
	if tid == "" {
		return
	}
	in.TraceID = tid
	clampVoicePerfRecordValues(&in)
	s.mu.Lock()
	compactSnap := s.ensureLoadedLocked()
	rec := s.upsertInMemoryLocked(&in)
	cp := cloneVoicePerfRecord(rec)
	gen := s.writeGen.Load()
	s.mu.Unlock()
	if len(compactSnap) > 0 {
		s.enqueueCompact(compactSnap, gen)
	}
	s.enqueueRecord(cp, gen)
}

func (s *voicePerfStore) RecordServerPush(traceID, voiceSessionID string, mainWaitMs, summaryLlmMs int64, replyChars int) {
	if s == nil || !s.enabled.Load() {
		return
	}
	tid := sanitizeVoicePerfID(traceID)
	if tid == "" {
		return
	}
	nowMs := time.Now().UnixMilli()
	mainWaitMs = clampDurationMs(mainWaitMs)
	summaryLlmMs = clampDurationMs(summaryLlmMs)
	replyChars = clampCountInt(replyChars, voicePerfMaxCount)
	s.mu.Lock()
	compactSnap := s.ensureLoadedLocked()
	rec := s.ensureRecordLocked(tid)
	if rec.VoiceSessionID == "" && voiceSessionID != "" {
		rec.VoiceSessionID = sanitizeVoiceSessionID(voiceSessionID)
	}
	if rec.Server == nil {
		rec.Server = &voiceServerPerf{}
	}
	if mainWaitMs > 0 {
		rec.Server.MainSessionWaitMs = mainWaitMs
	}
	if summaryLlmMs > 0 {
		rec.Server.SummaryLlmMs = summaryLlmMs
	}
	rec.Server.PushSentMs = nowMs
	if replyChars > 0 {
		rec.Server.ReplyChars = replyChars
	}
	rec.UpdatedAtMs = nowMs
	cp := cloneVoicePerfRecord(rec)
	gen := s.writeGen.Load()
	s.mu.Unlock()
	if len(compactSnap) > 0 {
		s.enqueueCompact(compactSnap, gen)
	}
	s.enqueueRecord(cp, gen)
}

func (s *voicePerfStore) RecordServerTTS(traceID string, durMs int64, audioBytes int, errKind string) {
	if s == nil || !s.enabled.Load() {
		return
	}
	tid := sanitizeVoicePerfID(traceID)
	if tid == "" {
		return
	}
	nowMs := time.Now().UnixMilli()
	durMs = clampDurationMs(durMs)
	audioBytes = clampCountInt(audioBytes, voicePerfMaxBytes)
	s.mu.Lock()
	compactSnap := s.ensureLoadedLocked()
	rec := s.ensureRecordLocked(tid)
	if rec.Server == nil {
		rec.Server = &voiceServerPerf{}
	}
	rec.Server.TtsCalls = clampCountInt(rec.Server.TtsCalls+1, voicePerfMaxCount)
	if rec.Server.TtsFirstMs == 0 && durMs > 0 {
		rec.Server.TtsFirstMs = durMs
	}
	if durMs > 0 {
		rec.Server.TtsTotalMs = clampDurationMs(rec.Server.TtsTotalMs + durMs)
	}
	if audioBytes > 0 {
		rec.Server.TtsBytes = clampCountInt(rec.Server.TtsBytes+audioBytes, voicePerfMaxBytes)
	}
	if errKind != "" {
		rec.Server.TtsErrors = clampCountInt(rec.Server.TtsErrors+1, voicePerfMaxCount)
		if rec.Server.ErrorStage == "" {
			rec.Server.ErrorStage = "tts"
			rec.Server.ErrorKind = sanitizeVoicePerfTag(errKind, 64)
		}
	}
	rec.UpdatedAtMs = nowMs
	cp := cloneVoicePerfRecord(rec)
	gen := s.writeGen.Load()
	s.mu.Unlock()
	if len(compactSnap) > 0 {
		s.enqueueCompact(compactSnap, gen)
	}
	s.enqueueRecord(cp, gen)
}

func (s *voicePerfStore) RecordClientReport(in voicePerfRecord, device, appVersion string) error {
	if s == nil {
		return nil
	}
	tid := sanitizeVoicePerfID(in.TraceID)
	if tid == "" {
		return errors.New("invalid or missing trace_id")
	}
	// Drop client reports when tracing is disabled so off-state incurs zero disk/memory work.
	if !s.enabled.Load() {
		return nil
	}
	now := time.Now()
	nowMs := now.UnixMilli()
	in.TraceID = tid
	in.TurnID = sanitizeVoicePerfID(in.TurnID)
	if in.VoiceSessionID != "" {
		in.VoiceSessionID = sanitizeVoiceSessionID(in.VoiceSessionID)
	}
	in.CreatedAtMs = clampClientTimestampMs(in.CreatedAtMs, nowMs)
	in.UpdatedAtMs = nowMs
	in.EngineMode = sanitizeVoicePerfTag(in.EngineMode, 32)
	in.Model = sanitizeVoicePerfTag(in.Model, 64)
	in.RouteSource = sanitizeVoicePerfTag(in.RouteSource, 32)
	in.Status = sanitizeVoicePerfTag(in.Status, 24)
	in.ErrorStage = sanitizeVoicePerfTag(in.ErrorStage, 32)
	in.ErrorKind = sanitizeVoicePerfTag(in.ErrorKind, 64)
	if device != "" {
		in.Device = sanitizeVoicePerfTag(device, 64)
	} else {
		in.Device = sanitizeVoicePerfTag(in.Device, 64)
	}
	if appVersion != "" {
		in.AppVersion = sanitizeVoicePerfTag(appVersion, 32)
	} else {
		in.AppVersion = sanitizeVoicePerfTag(in.AppVersion, 32)
	}
	if in.Client != nil {
		c := in.Client
		c.AudioRoute = sanitizeVoicePerfTag(c.AudioRoute, 24)
		c.TtsProvider = sanitizeVoicePerfTag(c.TtsProvider, 24)
		c.Status = sanitizeVoicePerfTag(c.Status, 24)
		c.ErrorStage = sanitizeVoicePerfTag(c.ErrorStage, 32)
		c.ErrorKind = sanitizeVoicePerfTag(c.ErrorKind, 64)
		c.CaptureStartMs = clampClientTimestampMs(c.CaptureStartMs, nowMs)
		c.CaptureEndMs = clampClientTimestampMs(c.CaptureEndMs, nowMs)
		c.AsrStartMs = clampClientTimestampMs(c.AsrStartMs, nowMs)
		c.AsrEndMs = clampClientTimestampMs(c.AsrEndMs, nowMs)
		c.NetReqStartMs = clampClientTimestampMs(c.NetReqStartMs, nowMs)
		c.NetFirstByteMs = clampClientTimestampMs(c.NetFirstByteMs, nowMs)
		c.NetFirstDeltaMs = clampClientTimestampMs(c.NetFirstDeltaMs, nowMs)
		c.NetDoneMs = clampClientTimestampMs(c.NetDoneMs, nowMs)
		c.PushReceivedMs = clampClientTimestampMs(c.PushReceivedMs, nowMs)
		c.TtsSynthStartMs = clampClientTimestampMs(c.TtsSynthStartMs, nowMs)
		c.TtsFirstSynthEndMs = clampClientTimestampMs(c.TtsFirstSynthEndMs, nowMs)
		c.TtsSynthEndMs = clampClientTimestampMs(c.TtsSynthEndMs, nowMs)
		c.PlayStartMs = clampClientTimestampMs(c.PlayStartMs, nowMs)
		c.PlayEndMs = clampClientTimestampMs(c.PlayEndMs, nowMs)
		if len(c.StageRatios) > 16 {
			c.StageRatios = nil
		} else if len(c.StageRatios) > 0 {
			cleanRatios := make(map[string]float64, len(c.StageRatios))
			for k, v := range c.StageRatios {
				ck := sanitizeVoicePerfTag(k, 32)
				if ck != "" && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 {
					cleanRatios[ck] = math.Round(v*10) / 10
				}
			}
			c.StageRatios = cleanRatios
		}
	}
	// Never trust client-injected Server payload; server metrics are authoritative.
	in.Server = nil
	clampVoicePerfRecordValues(&in)

	s.mu.Lock()
	if !s.allowClientReportLocked(now) {
		s.mu.Unlock()
		return errVoicePerfRateLimited
	}
	compactSnap := s.ensureLoadedLocked()
	rec := s.upsertInMemoryLocked(&in)
	cp := cloneVoicePerfRecord(rec)
	gen := s.writeGen.Load()
	s.mu.Unlock()
	if len(compactSnap) > 0 {
		s.enqueueCompact(compactSnap, gen)
	}
	s.enqueueRecord(cp, gen)
	return nil
}

func (s *voicePerfStore) ensureRecordLocked(tid string) *voicePerfRecord {
	if rec, ok := s.byTrace[tid]; ok {
		return rec
	}
	nowMs := time.Now().UnixMilli()
	rec := &voicePerfRecord{
		TraceID:     tid,
		CreatedAtMs: nowMs,
		UpdatedAtMs: nowMs,
	}
	s.byTrace[tid] = rec
	s.order = append(s.order, tid)
	if len(s.order) > voicePerfMaxMemoryRecords {
		evict := s.order[0]
		s.order = s.order[1:]
		delete(s.byTrace, evict)
	}
	return rec
}

func (s *voicePerfStore) upsertInMemoryLocked(in *voicePerfRecord) *voicePerfRecord {
	rec := s.ensureRecordLocked(in.TraceID)
	nowMs := time.Now().UnixMilli()
	if in.CreatedAtMs > 0 && (rec.CreatedAtMs == 0 || in.CreatedAtMs < rec.CreatedAtMs) {
		rec.CreatedAtMs = in.CreatedAtMs
	}
	if in.UpdatedAtMs > rec.UpdatedAtMs {
		rec.UpdatedAtMs = in.UpdatedAtMs
	} else {
		rec.UpdatedAtMs = nowMs
	}
	if in.TurnID != "" {
		rec.TurnID = in.TurnID
	}
	if in.VoiceSessionID != "" {
		rec.VoiceSessionID = in.VoiceSessionID
	}
	if in.EngineMode != "" {
		rec.EngineMode = in.EngineMode
	}
	if in.Model != "" {
		rec.Model = in.Model
	}
	if in.RouteSource != "" {
		rec.RouteSource = in.RouteSource
	}
	if in.Device != "" {
		rec.Device = in.Device
	}
	if in.AppVersion != "" {
		rec.AppVersion = in.AppVersion
	}
	if in.Client != nil {
		cp := *in.Client
		if in.Client.StageRatios != nil {
			cp.StageRatios = make(map[string]float64, len(in.Client.StageRatios))
			for k, v := range in.Client.StageRatios {
				cp.StageRatios[k] = v
			}
		}
		rec.Client = &cp
	}
	if in.Server != nil {
		if rec.Server == nil {
			cp := *in.Server
			rec.Server = &cp
		} else {
			mergeVoiceServerPerf(rec.Server, in.Server)
		}
	}
	// Resolve unified status & error fields (errors take priority over ok).
	if in.ErrorStage != "" {
		rec.ErrorStage = in.ErrorStage
	}
	if in.ErrorKind != "" {
		rec.ErrorKind = in.ErrorKind
	}
	if in.Status != "" && (rec.Status == "" || rec.Status == "ok" || in.Status == "error" || in.Status == "timeout") {
		rec.Status = in.Status
	}
	if rec.Status == "" {
		if rec.ErrorStage != "" || rec.ErrorKind != "" {
			rec.Status = "error"
		} else {
			rec.Status = "ok"
		}
	}
	return rec
}

func mergeVoiceServerPerf(dst, src *voiceServerPerf) {
	if src.ReqReceivedMs > 0 {
		dst.ReqReceivedMs = src.ReqReceivedMs
	}
	if src.AuthMs > 0 {
		dst.AuthMs = src.AuthMs
	}
	if src.RouteMs > 0 {
		dst.RouteMs = src.RouteMs
	}
	if src.HasSnapshot || src.SnapshotMs > 0 {
		dst.HasSnapshot = true
		dst.SnapshotMs = src.SnapshotMs
	}
	if src.ToolExecMs > 0 {
		dst.ToolExecMs = src.ToolExecMs
	}
	if src.DeferredToPush {
		dst.DeferredToPush = true
	}
	if src.UpstreamStartMs > 0 {
		dst.UpstreamStartMs = src.UpstreamStartMs
	}
	if src.UpstreamEndMs > 0 {
		dst.UpstreamEndMs = src.UpstreamEndMs
	}
	if src.UpstreamMs > 0 {
		dst.UpstreamMs = src.UpstreamMs
	}
	if src.FirstTokenMs > 0 {
		dst.FirstTokenMs = src.FirstTokenMs
	}
	if src.UpstreamFirstTokenMs > 0 {
		dst.UpstreamFirstTokenMs = src.UpstreamFirstTokenMs
	}
	if src.StreamDoneMs > 0 {
		dst.StreamDoneMs = src.StreamDoneMs
	}
	if src.RespEndMs > 0 {
		dst.RespEndMs = src.RespEndMs
	}
	if src.ServerTotalMs > 0 {
		dst.ServerTotalMs = src.ServerTotalMs
	}
	if src.ToolCallsCount > 0 {
		dst.ToolCallsCount = src.ToolCallsCount
	}
	if src.FallbackCount > 0 {
		dst.FallbackCount = src.FallbackCount
	}
	if src.ReplyChars > 0 {
		dst.ReplyChars = src.ReplyChars
	}
	if src.ReasoningChars > 0 {
		dst.ReasoningChars = src.ReasoningChars
	}
	if src.PromptTokens > 0 {
		dst.PromptTokens = src.PromptTokens
	}
	if src.CompletionTokens > 0 {
		dst.CompletionTokens = src.CompletionTokens
	}
	if src.CachedTokens > 0 {
		dst.CachedTokens = src.CachedTokens
	}
	if len(src.ToolNames) > 0 {
		dst.ToolNames = append([]string(nil), src.ToolNames...)
	}
	if src.ToolMode != "" {
		dst.ToolMode = src.ToolMode
	}
	if src.FinishReason != "" {
		dst.FinishReason = src.FinishReason
	}
	if src.ThinkingStrategy != "" {
		dst.ThinkingStrategy = src.ThinkingStrategy
	}
	if src.MainSessionWaitMs > 0 {
		dst.MainSessionWaitMs = src.MainSessionWaitMs
	}
	if src.SummaryLlmMs > 0 {
		dst.SummaryLlmMs = src.SummaryLlmMs
	}
	if src.PushSentMs > 0 {
		dst.PushSentMs = src.PushSentMs
	}
	if src.TtsCalls > 0 {
		dst.TtsCalls = src.TtsCalls
	}
	if src.TtsFirstMs > 0 {
		dst.TtsFirstMs = src.TtsFirstMs
	}
	if src.TtsTotalMs > 0 {
		dst.TtsTotalMs = src.TtsTotalMs
	}
	if src.TtsBytes > 0 {
		dst.TtsBytes = src.TtsBytes
	}
	if src.TtsErrors > 0 {
		dst.TtsErrors = src.TtsErrors
	}
	if src.ErrorStage != "" && dst.ErrorStage == "" {
		dst.ErrorStage = src.ErrorStage
	}
	if src.ErrorKind != "" && dst.ErrorKind == "" {
		dst.ErrorKind = src.ErrorKind
	}
}

func cloneVoicePerfRecord(r *voicePerfRecord) voicePerfRecord {
	cp := *r
	if r.Client != nil {
		c := *r.Client
		if r.Client.StageRatios != nil {
			c.StageRatios = make(map[string]float64, len(r.Client.StageRatios))
			for k, v := range r.Client.StageRatios {
				c.StageRatios[k] = v
			}
		}
		cp.Client = &c
	}
	if r.Server != nil {
		sv := *r.Server
		if len(r.Server.ToolNames) > 0 {
			sv.ToolNames = append([]string(nil), r.Server.ToolNames...)
		}
		cp.Server = &sv
	}
	return cp
}

func (s *voicePerfStore) appendRecordIO(rec voicePerfRecord) bool {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return false
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return false
	}
	f, err := os.OpenFile(s.traceLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_, _ = f.Write(raw)
	_, _ = f.Write([]byte{'\n'})
	_ = f.Close()

	s.appendCount++
	if s.appendCount >= 100 {
		s.appendCount = 0
		if fi, statErr := os.Stat(s.traceLogPath()); statErr == nil && fi.Size() > voicePerfMaxFileBytes {
			return true
		}
	}
	return false
}

func (s *voicePerfStore) compactSnapshotIO(snap []voicePerfRecord) {
	if len(snap) == 0 {
		return
	}
	var buf strings.Builder
	for _, rec := range snap {
		if raw, merr := json.Marshal(rec); merr == nil {
			buf.Write(raw)
			buf.WriteByte('\n')
		}
	}
	if err := writeAtomicTempFile(s.dir, s.traceLogPath(), "voice-perf-compact-*.tmp", []byte(buf.String())); err != nil {
		log.Printf("[voice-perf] compact trace log failed: %v", err)
	}
}

func (s *voicePerfStore) Clear() error {
	if s == nil {
		return nil
	}
	// Strict lock order ioMu -> mu (writer loop never acquires mu while holding ioMu)
	// guarantees neither pre-Clear stale dirty write-back nor post-Clear new-write deletion.
	s.ioMu.Lock()
	s.mu.Lock()
	s.writeGen.Add(1)
	s.loaded = true
	s.byTrace = make(map[string]*voicePerfRecord)
	s.order = nil
	s.mu.Unlock()
	s.appendCount = 0
	err := os.Remove(s.traceLogPath())
	s.ioMu.Unlock()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Analyze queries merged voice perf records by trace_id or time window and returns summary statistics,
// P50/P90/P95 percentiles, slowest-stage bottleneck detection, and a concise Chinese summary.
func (s *voicePerfStore) Analyze(opts voicePerfQueryOpts) voicePerfAnalysis {
	res := voicePerfAnalysis{
		Enabled: s != nil && s.enabled.Load(),
		Stages:  []voicePerfStageStat{},
		Traces:  []voicePerfRecord{},
	}
	if s == nil {
		res.SummaryText = "性能埋点存储未初始化。"
		return res
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > voicePerfMaxMemoryRecords {
		limit = voicePerfMaxMemoryRecords
	}

	s.mu.Lock()
	compactSnap := s.ensureLoadedLocked()
	var matched []voicePerfRecord
	if tid := sanitizeVoicePerfID(opts.TraceID); tid != "" {
		if rec, ok := s.byTrace[tid]; ok {
			matched = append(matched, cloneVoicePerfRecord(rec))
		}
	} else if strings.TrimSpace(opts.TraceID) == "" {
		sinceMs := int64(0)
		if !opts.Since.IsZero() {
			sinceMs = opts.Since.UnixMilli()
		}
		untilMs := int64(0)
		if !opts.Until.IsZero() {
			untilMs = opts.Until.UnixMilli()
		}
		engFilter := strings.TrimSpace(strings.ToLower(opts.EngineMode))
		// Iterate newest first.
		for i := len(s.order) - 1; i >= 0; i-- {
			rec, ok := s.byTrace[s.order[i]]
			if !ok {
				continue
			}
			ts := rec.CreatedAtMs
			if ts == 0 {
				ts = rec.UpdatedAtMs
			}
			if sinceMs > 0 && ts < sinceMs {
				continue
			}
			if untilMs > 0 && ts > untilMs {
				continue
			}
			if engFilter != "" && strings.ToLower(rec.EngineMode) != engFilter {
				continue
			}
			matched = append(matched, cloneVoicePerfRecord(rec))
			if len(matched) >= limit {
				break
			}
		}
	}
	gen := s.writeGen.Load()
	s.mu.Unlock()
	if len(compactSnap) > 0 {
		s.enqueueCompact(compactSnap, gen)
	}

	res.TotalMatched = len(matched)
	res.Traces = matched
	if len(matched) == 0 {
		if strings.TrimSpace(opts.TraceID) != "" {
			cleanTID := sanitizeVoicePerfTag(opts.TraceID, 64)
			res.SummaryText = fmt.Sprintf("未找到 trace_id=%s 的性能记录（埋点开关=%v）。", cleanTID, res.Enabled)
		} else {
			res.SummaryText = fmt.Sprintf("指定范围内暂无语音性能埋点记录（埋点开关=%v）。", res.Enabled)
		}
		return res
	}

	type stageDef struct {
		key         string
		label       string
		waitStage   bool // counts as latency bottleneck candidate (excludes user speech recording & audio playback duration)
		extractFunc func(r voicePerfRecord) (int64, bool)
	}
	defs := []stageDef{
		{key: "capture_duration_ms", label: "端侧收音时长", waitStage: false, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && (r.Client.CaptureDurationMs > 0 || r.Client.CaptureStartMs > 0) {
				return r.Client.CaptureDurationMs, true
			}
			return 0, false
		}},
		{key: "eou_wait_ms", label: "尾音断句等待", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && (r.Client.EouWaitMs > 0 || r.Client.CaptureDurationMs > 0) {
				return r.Client.EouWaitMs, true
			}
			return 0, false
		}},
		{key: "asr_duration_ms", label: "端侧ASR识别", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && (r.Client.AsrDurationMs > 0 || r.Client.AsrChars > 0 || r.Client.AsrStartMs > 0) {
				return r.Client.AsrDurationMs, true
			}
			return 0, false
		}},
		{key: "net_ttfb_ms", label: "上行网络首包", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && (r.Client.NetTtfbMs > 0 || r.Client.NetFirstByteMs > 0) {
				return r.Client.NetTtfbMs, true
			}
			return 0, false
		}},
		{key: "server_auth_ms", label: "服务端鉴权", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.ReqReceivedMs > 0 {
				return r.Server.AuthMs, true
			}
			return 0, false
		}},
		{key: "server_route_ms", label: "服务端路由", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.ReqReceivedMs > 0 {
				return r.Server.RouteMs, true
			}
			return 0, false
		}},
		{key: "server_snapshot_ms", label: "焦点快照构建", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && (r.Server.HasSnapshot || r.Server.SnapshotMs > 0) {
				return r.Server.SnapshotMs, true
			}
			return 0, false
		}},
		{key: "server_tool_exec_ms", label: "只读工具执行", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && (r.Server.ToolExecMs > 0 || r.Server.ToolCallsCount > 0) {
				return r.Server.ToolExecMs, true
			}
			return 0, false
		}},
		{key: "server_first_token_ms", label: "服务端首字/首包", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.FirstTokenMs > 0 {
				return r.Server.FirstTokenMs, true
			}
			return 0, false
		}},
		{key: "server_upstream_ms", label: "上游模型/调度耗时", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && (r.Server.UpstreamMs > 0 || r.Server.UpstreamStartMs > 0) {
				return r.Server.UpstreamMs, true
			}
			return 0, false
		}},
		{key: "server_main_wait_ms", label: "主会话生成等待", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.MainSessionWaitMs > 0 {
				return r.Server.MainSessionWaitMs, true
			}
			return 0, false
		}},
		{key: "server_summary_llm_ms", label: "主动推送摘要", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.SummaryLlmMs > 0 {
				return r.Server.SummaryLlmMs, true
			}
			return 0, false
		}},
		{key: "server_tts_first_ms", label: "服务端首句TTS合成", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && r.Server.TtsFirstMs > 0 {
				return r.Server.TtsFirstMs, true
			}
			return 0, false
		}},
		{key: "client_tts_first_ms", label: "端侧首句TTS获取", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && r.Client.TtsFirstSynthMs > 0 {
				return r.Client.TtsFirstSynthMs, true
			}
			return 0, false
		}},
		{key: "play_prep_ms", label: "端侧首句起播准备", waitStage: true, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && r.Client.PlayPrepMs > 0 {
				return r.Client.PlayPrepMs, true
			}
			return 0, false
		}},
		{key: "play_duration_ms", label: "音频播报时长", waitStage: false, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && r.Client.PlayDurationMs > 0 {
				return r.Client.PlayDurationMs, true
			}
			return 0, false
		}},
		{key: "ttfa_from_speech_end_ms", label: "首声响应(说完→出声)", waitStage: false, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && r.Client.TtfaFromSpeechEndMs > 0 {
				return r.Client.TtfaFromSpeechEndMs, true
			}
			return 0, false
		}},
		{key: "server_total_ms", label: "服务端总耗时", waitStage: false, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Server != nil && (r.Server.ServerTotalMs > 0 || r.Server.ReqReceivedMs > 0) {
				return r.Server.ServerTotalMs, true
			}
			return 0, false
		}},
		{key: "client_total_ms", label: "端侧总耗时", waitStage: false, extractFunc: func(r voicePerfRecord) (int64, bool) {
			if r.Client != nil && r.Client.ClientTotalMs > 0 {
				return r.Client.ClientTotalMs, true
			}
			return 0, false
		}},
	}

	errByStage := make(map[string]int)
	for _, r := range matched {
		if r.Status == "error" || r.Status == "timeout" || r.ErrorStage != "" {
			res.ErrorCount++
			st := r.ErrorStage
			if st == "" {
				st = "unknown"
			}
			errByStage[st]++
		}
	}
	if len(errByStage) > 0 {
		res.ErrorByStage = errByStage
	}

	var bottlenecks []voicePerfBottleneck
	var ttfaStat *voicePerfStageStat
	for _, def := range defs {
		vals := make([]int64, 0, len(matched))
		var sum float64
		for _, r := range matched {
			if v, ok := def.extractFunc(r); ok {
				clamped := clampDurationMs(v)
				vals = append(vals, clamped)
				sum += float64(clamped)
			}
		}
		if len(vals) == 0 {
			continue
		}
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		st := voicePerfStageStat{
			Key:   def.key,
			Label: def.label,
			Count: len(vals),
			AvgMs: math.Round((sum/float64(len(vals)))*10) / 10,
			P50Ms: percentileInt64(vals, 50),
			P90Ms: percentileInt64(vals, 90),
			P95Ms: percentileInt64(vals, 95),
			MaxMs: vals[len(vals)-1],
		}
		res.Stages = append(res.Stages, st)
		if def.key == "ttfa_from_speech_end_ms" {
			cp := st
			ttfaStat = &cp
		}
		if def.waitStage && st.P90Ms > 0 {
			bottlenecks = append(bottlenecks, voicePerfBottleneck{
				Key:   st.Key,
				Label: st.Label,
				AvgMs: st.AvgMs,
				P90Ms: st.P90Ms,
			})
		}
	}

	sort.Slice(bottlenecks, func(i, j int) bool {
		if bottlenecks[i].P90Ms != bottlenecks[j].P90Ms {
			return bottlenecks[i].P90Ms > bottlenecks[j].P90Ms
		}
		return bottlenecks[i].AvgMs > bottlenecks[j].AvgMs
	})
	if len(bottlenecks) > 3 {
		bottlenecks = bottlenecks[:3]
	}
	res.Bottlenecks = bottlenecks
	res.SummaryText = formatVoicePerfSummary(res, ttfaStat)
	return res
}

func percentileInt64(sorted []int64, pct int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil((float64(pct)/100.0)*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func formatVoicePerfSummary(a voicePerfAnalysis, ttfa *voicePerfStageStat) string {
	var b strings.Builder
	if a.TotalMatched == 1 {
		r := a.Traces[0]
		fmt.Fprintf(&b, "单次语音链路 trace_id=%s（模式=%s，状态=%s）", r.TraceID, nonEmptyOrDash(r.EngineMode), nonEmptyOrDash(r.Status))
		if ttfa != nil {
			fmt.Fprintf(&b, "：用户说完到首声播出耗时 %dms", ttfa.P50Ms)
		}
		if len(a.Bottlenecks) > 0 {
			fmt.Fprintf(&b, "；最慢等待环节为「%s」（%dms）", a.Bottlenecks[0].Label, a.Bottlenecks[0].P90Ms)
		}
		if r.ErrorStage != "" {
			fmt.Fprintf(&b, "；异常节点=%s(%s)", r.ErrorStage, nonEmptyOrDash(r.ErrorKind))
		}
		b.WriteString("。")
		return b.String()
	}
	fmt.Fprintf(&b, "共分析 %d 轮语音交互（异常/超时 %d 次）", a.TotalMatched, a.ErrorCount)
	if ttfa != nil {
		fmt.Fprintf(&b, "：首声响应均值 %.0fms / P90 %dms / P95 %dms", ttfa.AvgMs, ttfa.P90Ms, ttfa.P95Ms)
	}
	if len(a.Bottlenecks) > 0 {
		fmt.Fprintf(&b, "；主要瓶颈集中在「%s」（均值 %.0fms / P90 %dms）", a.Bottlenecks[0].Label, a.Bottlenecks[0].AvgMs, a.Bottlenecks[0].P90Ms)
		if len(a.Bottlenecks) > 1 {
			fmt.Fprintf(&b, "，其次为「%s」（P90 %dms）", a.Bottlenecks[1].Label, a.Bottlenecks[1].P90Ms)
		}
	}
	b.WriteString("。")
	return b.String()
}

func nonEmptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func parseVoicePerfTimeParam(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	// Support relative shorthand like "30m", "2h", "7d".
	if strings.HasSuffix(s, "d") && len(s) >= 2 {
		if days, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && days > 0 {
			return now.Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if dur, err := time.ParseDuration(s); err == nil && dur > 0 {
		return now.Add(-dur), nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 1_000_000_000_000 {
		return time.UnixMilli(ms), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid time format: %q (use e.g. 1h, 24h, 7d, or RFC3339)", raw)
}

func formatVoicePerfTextReport(a voicePerfAnalysis) string {
	var b strings.Builder
	fmt.Fprintf(&b, "语音性能埋点分析（开关: %v | 匹配轮次: %d | 异常: %d）\n", a.Enabled, a.TotalMatched, a.ErrorCount)
	fmt.Fprintf(&b, "结论: %s\n", a.SummaryText)
	if len(a.Traces) > 0 {
		var reasonTurns, totalReasonChars, firstFallbackTurns int
		for _, r := range a.Traces {
			if r.Server != nil && r.Server.ReasoningChars > 0 {
				reasonTurns++
				totalReasonChars += r.Server.ReasoningChars
			}
			if r.Client != nil && r.Client.TtsFirstFallback {
				firstFallbackTurns++
			}
		}
		if reasonTurns > 0 || firstFallbackTurns > 0 {
			var extras []string
			if reasonTurns > 0 {
				extras = append(extras, fmt.Sprintf("上游隐藏思考: %d/%d 轮（累计 %d 字）", reasonTurns, len(a.Traces), totalReasonChars))
			}
			if firstFallbackTurns > 0 {
				extras = append(extras, fmt.Sprintf("首句TTS降级系统音色: %d/%d 轮", firstFallbackTurns, len(a.Traces)))
			}
			fmt.Fprintf(&b, "补充信号: %s\n", strings.Join(extras, " | "))
		}
	}
	if len(a.Stages) > 0 {
		b.WriteString("\n分段耗时统计 (ms):\n")
		fmt.Fprintf(&b, "  %-22s %5s %8s %8s %8s %8s %8s\n", "环节", "样本", "均值", "P50", "P90", "P95", "最大")
		for _, st := range a.Stages {
			fmt.Fprintf(&b, "  %-22s %5d %8.1f %8d %8d %8d %8d\n", st.Label, st.Count, st.AvgMs, st.P50Ms, st.P90Ms, st.P95Ms, st.MaxMs)
		}
	}
	if len(a.Bottlenecks) > 0 {
		b.WriteString("\n最慢等待环节 Top:\n")
		for i, bn := range a.Bottlenecks {
			fmt.Fprintf(&b, "  %d. %s — 均值 %.1fms / P90 %dms\n", i+1, bn.Label, bn.AvgMs, bn.P90Ms)
		}
	}
	if len(a.ErrorByStage) > 0 {
		b.WriteString("\n异常/超时分布:\n")
		keys := make([]string, 0, len(a.ErrorByStage))
		for k := range a.ErrorByStage {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "  - %s: %d 次\n", k, a.ErrorByStage[k])
		}
	}
	if a.TotalMatched == 1 {
		r := a.Traces[0]
		b.WriteString("\n单轮明细:\n")
		fmt.Fprintf(&b, "  trace_id=%s turn_id=%s mode=%s model=%s source=%s status=%s\n",
			r.TraceID, nonEmptyOrDash(r.TurnID), nonEmptyOrDash(r.EngineMode), nonEmptyOrDash(r.Model), nonEmptyOrDash(r.RouteSource), nonEmptyOrDash(r.Status))
		if r.Client != nil {
			c := r.Client
			prepSeg := ""
			if c.PlayPrepMs > 0 {
				prepSeg = fmt.Sprintf(" 起播准备=%dms", c.PlayPrepMs)
			}
			fbTag := ""
			if c.TtsFirstFallback {
				fbTag = " [首句降级系统TTS]"
			}
			fmt.Fprintf(&b, "  [端侧] 录音=%dms 断句等待=%dms ASR=%dms(%d字) 网络首包=%dms 网络总=%dms 首句TTS=%dms(%s/%d句)%s 播报=%dms 首声=%dms 端侧总=%dms%s\n",
				c.CaptureDurationMs, c.EouWaitMs, c.AsrDurationMs, c.AsrChars, c.NetTtfbMs, c.NetTotalMs,
				c.TtsFirstSynthMs, nonEmptyOrDash(c.TtsProvider), c.TtsSentenceCount, prepSeg, c.PlayDurationMs, c.TtfaFromSpeechEndMs, c.ClientTotalMs, fbTag)
			if len(c.StageRatios) > 0 {
				rk := make([]string, 0, len(c.StageRatios))
				for k := range c.StageRatios {
					rk = append(rk, k)
				}
				sort.Strings(rk)
				parts := make([]string, 0, len(rk))
				for _, k := range rk {
					parts = append(parts, fmt.Sprintf("%s=%.1f%%", k, c.StageRatios[k]))
				}
				fmt.Fprintf(&b, "  [占比] %s\n", strings.Join(parts, ", "))
			}
		}
		if r.Server != nil {
			sv := r.Server
			deferTag := ""
			if sv.DeferredToPush {
				deferTag = " [异步推播]"
			}
			reasonSeg := ""
			if sv.ReasoningChars > 0 {
				reasonSeg = fmt.Sprintf(" 隐藏思考=%d字", sv.ReasoningChars)
			}
			fmt.Fprintf(&b, "  [服务端] 鉴权=%dms 路由=%dms 快照=%dms 工具=%dms 首字=%dms 上游=%dms 流式完成=%dms 主会话等待=%dms 摘要=%dms TTS=%dms(%d次/%dB) 服务端总=%dms%s%s\n",
				sv.AuthMs, sv.RouteMs, sv.SnapshotMs, sv.ToolExecMs, sv.FirstTokenMs, sv.UpstreamMs, sv.StreamDoneMs,
				sv.MainSessionWaitMs, sv.SummaryLlmMs, sv.TtsTotalMs, sv.TtsCalls, sv.TtsBytes, sv.ServerTotalMs, reasonSeg, deferTag)
		}
	}
	return b.String()
}

// registerVoicePerfRoutes extends the existing /api/diag/ namespace without creating a parallel channel.
func (h *diagHub) registerVoicePerfRoutes(mux *http.ServeMux, checkAuth func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("/api/diag/voice-perf/config", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		store := h.voicePerf
		if store == nil {
			http.Error(w, "voice perf store unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"enabled": store.IsEnabled(),
				"file":    filepath.Base(store.traceLogPath()),
			})
		case http.MethodPost, http.MethodPut:
			r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
			var req struct {
				Enabled *bool `json:"enabled"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
				http.Error(w, "invalid json: enabled boolean required", http.StatusBadRequest)
				return
			}
			if err := store.SetEnabled(*req.Enabled); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"enabled": store.IsEnabled(),
			})
		default:
			http.Error(w, "GET/POST/PUT only", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/diag/voice-perf/report", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		store := h.voicePerf
		if store == nil {
			http.Error(w, "voice perf store unavailable", http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, voicePerfMaxReportBody)
		var rec voicePerfRecord
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := store.RecordClientReport(rec, rec.Device, rec.AppVersion); err != nil {
			if errors.Is(err, errVoicePerfRateLimited) {
				http.Error(w, err.Error(), http.StatusTooManyRequests)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"enabled":  store.IsEnabled(),
			"trace_id": sanitizeVoicePerfID(rec.TraceID),
		})
	})

	mux.HandleFunc("/api/diag/voice-perf/traces", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		store := h.voicePerf
		if store == nil {
			http.Error(w, "voice perf store unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodDelete:
			if err := store.Clear(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case http.MethodGet:
			q := r.URL.Query()
			now := time.Now()
			since, err := parseVoicePerfTimeParam(q.Get("since"), now)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			until, err := parseVoicePerfTimeParam(q.Get("until"), now)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			limit := 100
			if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
				if n, nerr := strconv.Atoi(raw); nerr == nil && n > 0 {
					limit = n
				}
			}
			analysis := store.Analyze(voicePerfQueryOpts{
				TraceID:    q.Get("trace_id"),
				Since:      since,
				Until:      until,
				EngineMode: q.Get("engine_mode"),
				Limit:      limit,
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"analysis": analysis,
			})
		default:
			http.Error(w, "GET/DELETE only", http.StatusMethodNotAllowed)
		}
	})
}

func runVoicePerfCLI(args []string) int {
	store := newVoicePerfStore(stateRootDir())
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("用法:")
		fmt.Println("  iflyterm voice perf status                                          查看埋点开关状态与本地记录路径")
		fmt.Println("  iflyterm voice perf on | off                                        开启或关闭语音性能埋点（同步通知运行中服务）")
		fmt.Println("  iflyterm voice perf show <trace_id> [--json]                        查看单次语音交互端云全链路分段耗时")
		fmt.Println("  iflyterm voice perf report [--since 24h] [--until ...] [--limit 50] [--engine <mode>] [--json]")
		fmt.Println("                                                                      离线/在线汇总均值、P90/P95 与最慢环节定位")
		fmt.Println("  iflyterm voice perf clear                                           清空本地语音性能埋点记录")
		return 0
	}
	switch args[0] {
	case "status":
		fmt.Printf("语音性能埋点: %v\n", store.IsEnabled())
		fmt.Printf("配置文件: %s\n", store.configPath())
		fmt.Printf("落盘日志: %s\n", store.traceLogPath())
		a := store.Analyze(voicePerfQueryOpts{Limit: 500})
		fmt.Printf("已落盘轮次: %d\n", a.TotalMatched)
		return 0
	case "on", "off":
		on := args[0] == "on"
		if err := store.SetEnabled(on); err != nil {
			fmt.Fprintf(os.Stderr, "更新配置失败: %v\n", err)
			return 1
		}
		// Best-effort live sync to running web daemon so no restart is needed.
		syncVoicePerfToggleToLiveServer(on)
		if on {
			fmt.Println("已开启语音性能埋点（端侧与服务端即时生效，不含语音原文与隐私正文）。")
		} else {
			fmt.Println("已关闭语音性能埋点（关闭状态零额外开销）。")
		}
		return 0
	case "clear":
		// Prefer live daemon API first so in-memory cache + disk are cleared atomically without racing active writes.
		if !syncVoicePerfClearToLiveServer() {
			if err := store.Clear(); err != nil {
				fmt.Fprintf(os.Stderr, "清空失败: %v\n", err)
				return 1
			}
		}
		fmt.Println("已清空本地语音性能埋点记录。")
		return 0
	case "show":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法: iflyterm voice perf show <trace_id> [--json]")
			return 2
		}
		tid := strings.TrimSpace(args[1])
		asJSON := false
		for _, a := range args[2:] {
			if a == "--json" {
				asJSON = true
			}
		}
		analysis := store.Analyze(voicePerfQueryOpts{TraceID: tid})
		if asJSON {
			raw, _ := json.MarshalIndent(analysis, "", "  ")
			fmt.Println(string(raw))
			return 0
		}
		fmt.Print(formatVoicePerfTextReport(analysis))
		return 0
	case "report":
		opts := voicePerfQueryOpts{Limit: 100}
		asJSON := false
		now := time.Now()
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--json":
				asJSON = true
			case "--since":
				if i+1 < len(args) {
					i++
					t, err := parseVoicePerfTimeParam(args[i], now)
					if err != nil {
						fmt.Fprintf(os.Stderr, "参数 --since 无效: %v\n", err)
						return 2
					}
					opts.Since = t
				}
			case "--until":
				if i+1 < len(args) {
					i++
					t, err := parseVoicePerfTimeParam(args[i], now)
					if err != nil {
						fmt.Fprintf(os.Stderr, "参数 --until 无效: %v\n", err)
						return 2
					}
					opts.Until = t
				}
			case "--limit":
				if i+1 < len(args) {
					i++
					if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
						opts.Limit = n
					}
				}
			case "--engine":
				if i+1 < len(args) {
					i++
					opts.EngineMode = args[i]
				}
			}
		}
		analysis := store.Analyze(opts)
		if asJSON {
			raw, _ := json.MarshalIndent(analysis, "", "  ")
			fmt.Println(string(raw))
			return 0
		}
		fmt.Print(formatVoicePerfTextReport(analysis))
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s（运行 iflyterm voice perf --help 查看用法）\n", args[0])
		return 2
	}
}

// readLocalWebDaemonAccess returns local web daemon base URL and bearer token (web.json with web-token fallback).
func readLocalWebDaemonAccess() (string, string) {
	dir := stateRootDir()
	var port int
	var token string
	if raw, err := os.ReadFile(filepath.Join(dir, "web.json")); err == nil {
		var meta struct {
			Port  int    `json:"port"`
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			port = meta.Port
			token = strings.TrimSpace(meta.Token)
		}
	}
	if token == "" {
		if tokBytes, err := os.ReadFile(filepath.Join(dir, "web-token")); err == nil {
			token = strings.TrimSpace(string(tokBytes))
		}
	}
	if port <= 0 {
		return "", token
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port), token
}

func syncVoicePerfToggleToLiveServer(on bool) bool {
	baseURL, token := readLocalWebDaemonAccess()
	if baseURL == "" {
		return false
	}
	body, _ := json.Marshal(map[string]bool{"enabled": on})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/diag/voice-perf/config", strings.NewReader(string(body)))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil || resp == nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func syncVoicePerfClearToLiveServer() bool {
	baseURL, token := readLocalWebDaemonAccess()
	if baseURL == "" {
		return false
	}
	req, err := http.NewRequest(http.MethodDelete, baseURL+"/api/diag/voice-perf/traces", nil)
	if err != nil {
		return false
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil || resp == nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
