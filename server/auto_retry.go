package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	autoRetryErrorPattern         = "agent executor error: generating and executing: request failed: post"
	defaultAutoRetryMaxAttempts   = 3
	defaultAutoRetryBaseDelay     = 10 * time.Second
	defaultAutoRetryPrompt        = "继续"
	defaultPostSendCooldown       = 15 * time.Second
	defaultSuccessResetWindow     = 120 * time.Second
	defaultResizeGraceWindow      = 2500 * time.Millisecond
	defaultEnterDelay             = 80 * time.Millisecond
	defaultQuietActivityRunes     = 80
	defaultHandledSigMemoryWindow = 10 * time.Minute
	maxBusyDeferChecks            = 3
	busyDeferInterval             = 1200 * time.Millisecond
	wideContinuationRune          = rune(0)
)

type autoRetryValidationError struct {
	msg string
}

func (e autoRetryValidationError) Error() string { return e.msg }

// AutoRetryPersistentConfig is the user-editable persistent auto-retry configuration
// stored under stateRootDir()/auto-retry-config.json and exposed via /api/agy/auto-retry/config.
type AutoRetryPersistentConfig struct {
	Enabled      bool   `json:"enabled"`
	MaxAttempts  int    `json:"max_attempts"`
	BaseDelaySec int    `json:"base_delay_sec"`
	CooldownSec  int    `json:"cooldown_sec"`
	Prompt       string `json:"prompt"`
	EnvForcedOff bool   `json:"env_forced_off,omitempty"`
}

var (
	autoRetryConfigPathOverride string
	autoRetryConfigPathMu       sync.RWMutex
	autoRetryConfigWriteMu      sync.Mutex
	autoRetryConfigCacheMu      sync.Mutex
	autoRetryConfigCachePath    string
	autoRetryConfigCacheMtime   time.Time
	autoRetryConfigCacheChecked time.Time
	autoRetryConfigCacheVal     *AutoRetryPersistentConfig

	agyBindingStateCacheMu      sync.Mutex
	agyBindingStateCachePath    string
	agyBindingStateCacheMtime   time.Time
	agyBindingStateCacheChecked time.Time
	agyBindingStateCacheMap     map[uint32]agyBinding
	agyBindingsPathOverride     string

	reTimerDurationToken = regexp.MustCompile(`\b\d+(?:\.\d+)?\s*(?:ms|s|m|h)\b|\b\d{1,2}:\d{2}(?::\d{2})?\b`)
)

func autoRetryConfigPath() string {
	autoRetryConfigPathMu.RLock()
	ov := autoRetryConfigPathOverride
	autoRetryConfigPathMu.RUnlock()
	if ov != "" {
		return ov
	}
	return filepath.Join(stateRootDir(), "auto-retry-config.json")
}

func isAutoRetryEnvForcedOff() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("WT_MIRROR_AUTO_RETRY")))
	return v == "0" || v == "false" || v == "off" || v == "no"
}

func defaultAutoRetryPersistentConfig() AutoRetryPersistentConfig {
	return AutoRetryPersistentConfig{
		Enabled:      true,
		MaxAttempts:  defaultAutoRetryMaxAttempts,
		BaseDelaySec: int(defaultAutoRetryBaseDelay / time.Second),
		CooldownSec:  int(defaultPostSendCooldown / time.Second),
		Prompt:       defaultAutoRetryPrompt,
		EnvForcedOff: isAutoRetryEnvForcedOff(),
	}
}

func normalizeAutoRetryPersistentConfig(in AutoRetryPersistentConfig) (AutoRetryPersistentConfig, error) {
	out := in
	if out.MaxAttempts == 0 {
		out.MaxAttempts = defaultAutoRetryMaxAttempts
	}
	if out.MaxAttempts < 1 || out.MaxAttempts > 10 {
		return out, autoRetryValidationError{msg: "max_attempts 必须在 1 到 10 之间"}
	}
	if out.BaseDelaySec == 0 {
		out.BaseDelaySec = int(defaultAutoRetryBaseDelay / time.Second)
	}
	if out.BaseDelaySec < 3 || out.BaseDelaySec > 120 {
		return out, autoRetryValidationError{msg: "base_delay_sec 必须在 3 到 120 秒之间"}
	}
	if out.CooldownSec == 0 {
		out.CooldownSec = int(defaultPostSendCooldown / time.Second)
	}
	if out.CooldownSec < 5 || out.CooldownSec > 120 {
		return out, autoRetryValidationError{msg: "cooldown_sec 必须在 5 到 120 秒之间"}
	}
	out.Prompt = sanitizeSingleLine(out.Prompt)
	if out.Prompt == "" {
		out.Prompt = defaultAutoRetryPrompt
	}
	if utf8.RuneCountInString(out.Prompt) > 64 {
		return out, autoRetryValidationError{msg: "prompt 长度不能超过 64 个字符"}
	}
	for _, r := range out.Prompt {
		if unicode.IsControl(r) {
			return out, autoRetryValidationError{msg: "prompt 包含非法控制字符"}
		}
	}
	out.EnvForcedOff = isAutoRetryEnvForcedOff()
	return out, nil
}

func loadAutoRetryPersistentConfigCached(force bool) AutoRetryPersistentConfig {
	cfgPath := autoRetryConfigPath()
	now := time.Now()

	autoRetryConfigCacheMu.Lock()
	defer autoRetryConfigCacheMu.Unlock()

	if !force && autoRetryConfigCachePath == cfgPath && autoRetryConfigCacheVal != nil &&
		now.Sub(autoRetryConfigCacheChecked) < 2*time.Second {
		cp := *autoRetryConfigCacheVal
		cp.EnvForcedOff = isAutoRetryEnvForcedOff()
		return cp
	}
	autoRetryConfigCacheChecked = now

	fi, err := os.Stat(cfgPath)
	if err != nil {
		def := defaultAutoRetryPersistentConfig()
		autoRetryConfigCachePath = cfgPath
		autoRetryConfigCacheMtime = time.Time{}
		autoRetryConfigCacheVal = &def
		return def
	}
	if !force && autoRetryConfigCachePath == cfgPath && autoRetryConfigCacheVal != nil &&
		fi.ModTime().Equal(autoRetryConfigCacheMtime) {
		cp := *autoRetryConfigCacheVal
		cp.EnvForcedOff = isAutoRetryEnvForcedOff()
		return cp
	}

	raw, rerr := os.ReadFile(cfgPath)
	if rerr != nil {
		def := defaultAutoRetryPersistentConfig()
		autoRetryConfigCachePath = cfgPath
		autoRetryConfigCacheMtime = time.Time{}
		autoRetryConfigCacheVal = &def
		return def
	}
	loaded := defaultAutoRetryPersistentConfig()
	if jerr := json.Unmarshal(raw, &loaded); jerr == nil {
		if norm, nerr := normalizeAutoRetryPersistentConfig(loaded); nerr == nil {
			loaded = norm
		} else {
			// Fall back to safe defaults if on-disk file was manually corrupted with out-of-range fields.
			loaded = defaultAutoRetryPersistentConfig()
		}
	} else {
		loaded = defaultAutoRetryPersistentConfig()
	}
	loaded.EnvForcedOff = isAutoRetryEnvForcedOff()
	autoRetryConfigCachePath = cfgPath
	autoRetryConfigCacheMtime = fi.ModTime()
	cp := loaded
	autoRetryConfigCacheVal = &cp
	return loaded
}

func saveAutoRetryPersistentConfig(in AutoRetryPersistentConfig) (AutoRetryPersistentConfig, error) {
	autoRetryConfigWriteMu.Lock()
	defer autoRetryConfigWriteMu.Unlock()
	return saveAutoRetryPersistentConfigLocked(in)
}

func patchAutoRetryPersistentConfig(mutate func(*AutoRetryPersistentConfig)) (AutoRetryPersistentConfig, error) {
	autoRetryConfigWriteMu.Lock()
	defer autoRetryConfigWriteMu.Unlock()
	cur := loadAutoRetryPersistentConfigCached(true)
	mutate(&cur)
	return saveAutoRetryPersistentConfigLocked(cur)
}

func saveAutoRetryPersistentConfigLocked(in AutoRetryPersistentConfig) (AutoRetryPersistentConfig, error) {
	norm, err := normalizeAutoRetryPersistentConfig(in)
	if err != nil {
		return norm, err
	}
	toDisk := struct {
		Enabled      bool   `json:"enabled"`
		MaxAttempts  int    `json:"max_attempts"`
		BaseDelaySec int    `json:"base_delay_sec"`
		CooldownSec  int    `json:"cooldown_sec"`
		Prompt       string `json:"prompt"`
	}{
		Enabled:      norm.Enabled,
		MaxAttempts:  norm.MaxAttempts,
		BaseDelaySec: norm.BaseDelaySec,
		CooldownSec:  norm.CooldownSec,
		Prompt:       norm.Prompt,
	}
	data, err := json.MarshalIndent(toDisk, "", "  ")
	if err != nil {
		return norm, err
	}
	cfgPath := autoRetryConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return norm, err
	}
	if err := atomicWriteFile(cfgPath, append(data, '\n')); err != nil {
		return norm, err
	}
	autoRetryConfigCacheMu.Lock()
	autoRetryConfigCachePath = cfgPath
	if fi, serr := os.Stat(cfgPath); serr == nil {
		autoRetryConfigCacheMtime = fi.ModTime()
	}
	autoRetryConfigCacheChecked = time.Now()
	cp := norm
	autoRetryConfigCacheVal = &cp
	autoRetryConfigCacheMu.Unlock()
	return norm, nil
}

// isAgySessionBusyOrReviewing checks agy-bindings.json (cached ~1s) to see whether
// the agy session bound to wtPID is actively running or waiting for user review.
// In either state, auto-retry MUST NOT fire or inject "继续".
func isAgySessionBusyOrReviewing(wtPID uint32) bool {
	if wtPID == 0 {
		return false
	}
	agyBindingStateCacheMu.Lock()
	bPath := agyBindingsPathOverride
	if bPath == "" {
		bPath = filepath.Join(stateRootDir(), "agy-bindings.json")
	}
	now := time.Now()
	needRead := agyBindingStateCachePath != bPath ||
		agyBindingStateCacheMap == nil ||
		now.Sub(agyBindingStateCacheChecked) >= time.Second
	if needRead {
		agyBindingStateCacheChecked = now
		fi, err := os.Stat(bPath)
		if err != nil {
			agyBindingStateCachePath = bPath
			agyBindingStateCacheMtime = time.Time{}
			agyBindingStateCacheMap = map[uint32]agyBinding{}
		} else if agyBindingStateCachePath != bPath || !fi.ModTime().Equal(agyBindingStateCacheMtime) || agyBindingStateCacheMap == nil {
			if raw, rerr := os.ReadFile(bPath); rerr == nil {
				var list []agyBinding
				if json.Unmarshal(raw, &list) == nil {
					m := make(map[uint32]agyBinding, len(list))
					for _, b := range list {
						if b.WTPID != 0 {
							m[b.WTPID] = b
						}
					}
					agyBindingStateCacheMap = m
					agyBindingStateCachePath = bPath
					agyBindingStateCacheMtime = fi.ModTime()
				}
			}
		}
	}
	b, ok := agyBindingStateCacheMap[wtPID]
	agyBindingStateCacheMu.Unlock()
	if !ok {
		return false
	}
	st := freshHookRunState(b.RunState, b.UpdatedAt)
	return st == "running" || st == "needs_review"
}

// AutoRetryState represents the current auto-retry state for a mirrored terminal session.
type AutoRetryState struct {
	Status       string `json:"status"`        // "idle", "counting", "retrying", "exhausted"
	Attempt      int    `json:"attempt"`       // 1-based attempt number (1..MaxAttempts)
	MaxAttempts  int    `json:"max_attempts"`  // default 5
	DelaySec     int    `json:"delay_sec"`     // total delay seconds for current countdown
	RemainingSec int    `json:"remaining_sec"` // remaining countdown seconds
	Message      string `json:"message,omitempty"`
}

func (s AutoRetryState) Active() bool {
	return s.Status != "" && s.Status != "idle"
}

type autoRetryConfig struct {
	Enabled            bool
	MaxAttempts        int
	BaseDelay          time.Duration
	Prompt             string
	PostSendCooldown   time.Duration
	SuccessResetWindow time.Duration
	ResizeGraceWindow  time.Duration
	EnterDelay         time.Duration
	TickInterval       time.Duration
	QuietActivityRunes int
	BusyDeferInterval  time.Duration
}

func defaultAutoRetryConfig() autoRetryConfig {
	return loadEffectiveAutoRetryConfig(false)
}

func defaultAutoRetryConfigForce() autoRetryConfig {
	return loadEffectiveAutoRetryConfig(true)
}

func loadEffectiveAutoRetryConfig(force bool) autoRetryConfig {
	p := loadAutoRetryPersistentConfigCached(force)
	enabled := p.Enabled && !p.EnvForcedOff
	prompt := p.Prompt
	if envPrompt := sanitizeSingleLine(os.Getenv("WT_MIRROR_AUTO_RETRY_PROMPT")); envPrompt != "" {
		prompt = envPrompt
	}
	maxAttempts := p.MaxAttempts
	if envMax := strings.TrimSpace(os.Getenv("WT_MIRROR_AUTO_RETRY_MAX_ATTEMPTS")); envMax != "" {
		if n, err := strconv.Atoi(envMax); err == nil && n >= 1 && n <= 10 {
			maxAttempts = n
		}
	}
	baseDelay := time.Duration(p.BaseDelaySec) * time.Second
	if envDelay := strings.TrimSpace(os.Getenv("WT_MIRROR_AUTO_RETRY_BASE_DELAY_SEC")); envDelay != "" {
		if n, err := strconv.Atoi(envDelay); err == nil && n >= 3 && n <= 120 {
			baseDelay = time.Duration(n) * time.Second
		}
	}
	cooldown := time.Duration(p.CooldownSec) * time.Second
	if envCd := strings.TrimSpace(os.Getenv("WT_MIRROR_AUTO_RETRY_COOLDOWN_SEC")); envCd != "" {
		if n, err := strconv.Atoi(envCd); err == nil && n >= 5 && n <= 120 {
			cooldown = time.Duration(n) * time.Second
		}
	}
	return autoRetryConfig{
		Enabled:            enabled,
		MaxAttempts:        maxAttempts,
		BaseDelay:          baseDelay,
		Prompt:             prompt,
		PostSendCooldown:   cooldown,
		SuccessResetWindow: defaultSuccessResetWindow,
		ResizeGraceWindow:  defaultResizeGraceWindow,
		EnterDelay:         defaultEnterDelay,
		TickInterval:       time.Second,
		QuietActivityRunes: defaultQuietActivityRunes,
		BusyDeferInterval:  busyDeferInterval,
	}
}

// autoRetryWatcher monitors a ConPTY VT output stream for agy's transient POST error
// and triggers a linear-backoff countdown auto-retry (default 10s, 20s, 30s).
type autoRetryWatcher struct {
	cfg            autoRetryConfig
	isTargetActive func() bool
	isSessionBusy  func() bool
	sendInput      func(data []byte) error
	atomicSendFn   func(prompt []byte, enterDelay time.Duration, enter []byte) error
	configReloader func(force bool) autoRetryConfig
	onStateChange  func(st AutoRetryState)

	mu                      sync.Mutex
	screen                  *vtTextScreen
	closed                  bool
	state                   AutoRetryState
	attempts                int // completed auto-retry sends in current failure streak (0..MaxAttempts)
	baselineCount           int
	baselineSig             string
	lastHandledSig          string
	lastHandledAt           time.Time
	busyDeferCount          int
	countingStartScreenText string
	lastRetrySentAt         time.Time
	resizeGraceUntil        time.Time
	lastScanAt              time.Time
	gen                     uint64
	stopCountdown           chan struct{}
	stopResetTimer          chan struct{}
	deferredScanTimer       *time.Timer
	nowFunc                 func() time.Time
}

func newAutoRetryWatcher(
	cols, rows int,
	cfg autoRetryConfig,
	isTargetActive func() bool,
	sendInput func(data []byte) error,
	onStateChange func(st AutoRetryState),
) *autoRetryWatcher {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultAutoRetryMaxAttempts
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = defaultAutoRetryBaseDelay
	}
	if cfg.Prompt == "" {
		cfg.Prompt = defaultAutoRetryPrompt
	}
	if cfg.TickInterval <= 0 {
		cfg.TickInterval = time.Second
	}
	if cfg.QuietActivityRunes <= 0 {
		cfg.QuietActivityRunes = defaultQuietActivityRunes
	}
	if cfg.BusyDeferInterval <= 0 {
		cfg.BusyDeferInterval = busyDeferInterval
	}
	return &autoRetryWatcher{
		cfg:            cfg,
		isTargetActive: isTargetActive,
		sendInput:      sendInput,
		onStateChange:  onStateChange,
		screen:         newVTTextScreen(cols, rows),
		state:          AutoRetryState{Status: "idle", MaxAttempts: cfg.MaxAttempts},
		nowFunc:        time.Now,
	}
}

func (w *autoRetryWatcher) now() time.Time {
	if w.nowFunc != nil {
		return w.nowFunc()
	}
	return time.Now()
}

// SetConfigReloader installs a lightweight hot-reload hook (used by broker/legacyRetry)
// so toggling auto-retry via /api/agy/auto-retry/config takes effect without restarting tabs.
func (w *autoRetryWatcher) SetConfigReloader(fn func(force bool) autoRetryConfig) {
	w.mu.Lock()
	w.configReloader = fn
	w.mu.Unlock()
}

// SetSessionBusyHook installs a hook that returns true while the bound agy session is actively
// running or awaiting review (from agy-bindings.json). When busy, auto-retry defers briefly
// instead of immediately absorbing the baseline so async hook transitions to idle never drop
// a real POST failure.
func (w *autoRetryWatcher) SetSessionBusyHook(fn func() bool) {
	w.mu.Lock()
	w.isSessionBusy = fn
	w.mu.Unlock()
}

// ApplyConfig updates the watcher's runtime auto-retry config. Disabling auto-retry
// immediately cancels any active countdown and returns state to idle.
func (w *autoRetryWatcher) ApplyConfig(cfg autoRetryConfig) {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultAutoRetryMaxAttempts
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = defaultAutoRetryBaseDelay
	}
	if cfg.Prompt == "" {
		cfg.Prompt = defaultAutoRetryPrompt
	}
	if cfg.TickInterval <= 0 {
		cfg.TickInterval = time.Second
	}
	if cfg.QuietActivityRunes <= 0 {
		cfg.QuietActivityRunes = defaultQuietActivityRunes
	}
	if cfg.BusyDeferInterval <= 0 {
		cfg.BusyDeferInterval = busyDeferInterval
	}

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	wasEnabled := w.cfg.Enabled
	w.cfg = cfg
	w.state.MaxAttempts = cfg.MaxAttempts
	if !cfg.Enabled {
		// Fast path: already disabled and idle — avoid scanning screen or bumping gen on hot PTY Feed.
		if !wasEnabled && w.state.Status == "idle" {
			w.mu.Unlock()
			return
		}
		changed := w.state.Status != "idle"
		w.gen++
		w.stopTimersLocked()
		count, sig := w.screen.ScanError(autoRetryErrorPattern)
		w.baselineCount = count
		w.baselineSig = sig
		if sig != "" {
			w.lastHandledSig = sig
			w.lastHandledAt = w.now()
		}
		w.attempts = 0
		w.busyDeferCount = 0
		w.countingStartScreenText = ""
		w.state = AutoRetryState{
			Status:      "idle",
			MaxAttempts: cfg.MaxAttempts,
		}
		st := w.state
		cb := w.onStateChange
		w.mu.Unlock()
		if changed && cb != nil {
			cb(st)
		}
		return
	}
	w.mu.Unlock()
}

// State returns a snapshot of the current auto-retry state.
func (w *autoRetryWatcher) State() AutoRetryState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

// Close stops all background timers and prevents further retries.
func (w *autoRetryWatcher) Close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.gen++
	w.stopTimersLocked()
	w.mu.Unlock()
}

func (w *autoRetryWatcher) stopTimersLocked() {
	if w.stopCountdown != nil {
		close(w.stopCountdown)
		w.stopCountdown = nil
	}
	if w.stopResetTimer != nil {
		close(w.stopResetTimer)
		w.stopResetTimer = nil
	}
	if w.deferredScanTimer != nil {
		w.deferredScanTimer.Stop()
		w.deferredScanTimer = nil
	}
}

func (w *autoRetryWatcher) scheduleDeferredScanLocked(delay time.Duration) {
	if w.closed || delay <= 0 {
		return
	}
	if w.deferredScanTimer != nil {
		return
	}
	gen := w.gen
	w.deferredScanTimer = time.AfterFunc(delay, func() {
		w.mu.Lock()
		w.deferredScanTimer = nil
		if w.closed || w.gen != gen || w.state.Status == "counting" {
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
		w.evaluateScreen(true)
	})
}

// Seed feeds historical snapshot bytes (e.g. when attaching to an already running session)
// to establish baseline screen state without triggering an auto-retry.
func (w *autoRetryWatcher) Seed(raw []byte) {
	if len(raw) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.screen.Feed(raw)
	count, sig := w.screen.ScanError(autoRetryErrorPattern)
	w.baselineCount = count
	w.baselineSig = sig
	if sig != "" {
		w.lastHandledSig = sig
		w.lastHandledAt = w.now()
	}
}

// Resize notifies the virtual screen of terminal size changes and starts a short
// grace window so ConPTY reflow redraws never cause false-positive triggers.
func (w *autoRetryWatcher) Resize(cols, rows int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.screen.Resize(cols, rows)
	w.resizeGraceUntil = w.now().Add(w.cfg.ResizeGraceWindow)
}

// OnUserInput cancels any active countdown and resets streak/exhausted state when
// the user actually types on keyboard (ignoring focus/mouse/terminal-query responses).
func (w *autoRetryWatcher) OnUserInput(raw []byte) {
	if !isMeaningfulUserInput(raw) {
		return
	}
	w.cancelOrReset(true)
}

// Cancel explicitly cancels an active countdown or clears exhausted/retrying banner.
func (w *autoRetryWatcher) Cancel() {
	w.cancelOrReset(true)
}

func (w *autoRetryWatcher) cancelOrReset(resetStreak bool) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	changed := w.state.Status != "idle"
	w.gen++
	w.stopTimersLocked()
	// Snapshot current screen as baseline so the visible error does not re-trigger immediately.
	count, sig := w.screen.ScanError(autoRetryErrorPattern)
	w.baselineCount = count
	w.baselineSig = sig
	if resetStreak {
		w.attempts = 0
		w.lastRetrySentAt = time.Time{}
		w.lastHandledSig = ""
		w.lastHandledAt = time.Time{}
	}
	w.busyDeferCount = 0
	w.countingStartScreenText = ""
	w.state = AutoRetryState{
		Status:      "idle",
		MaxAttempts: w.cfg.MaxAttempts,
	}
	st := w.state
	w.mu.Unlock()

	if changed && w.onStateChange != nil {
		w.onStateChange(st)
	}
}

// RetryNow immediately executes a retry (usable during countdown or after exhaustion).
func (w *autoRetryWatcher) RetryNow() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	if w.state.Status == "exhausted" {
		// Manual retry after exhaustion starts a fresh cycle from attempt 1.
		w.attempts = 0
	}
	w.gen++
	gen := w.gen
	w.stopTimersLocked()
	nextAttempt := w.attempts + 1
	if nextAttempt > w.cfg.MaxAttempts {
		nextAttempt = w.cfg.MaxAttempts
	}
	w.mu.Unlock()

	go w.executeRetry(gen, nextAttempt)
}

// Feed ingests raw ConPTY output bytes. Designed to be fast and non-blocking on the hot path.
func (w *autoRetryWatcher) Feed(raw []byte) {
	if len(raw) == 0 {
		return
	}

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	// Always keep the virtual text screen updated so SnapshotScreenLines() works even when
	// auto-retry triggering itself is disabled (e.g. WT_MIRROR_AUTO_RETRY=0).
	w.screen.Feed(raw)
	reloader := w.configReloader
	w.mu.Unlock()

	if reloader != nil {
		w.ApplyConfig(reloader(false))
	}

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	if !w.cfg.Enabled {
		w.mu.Unlock()
		return
	}

	// While a countdown is actively running, check whether the virtual screen actually gained
	// substantial new non-error text (net screen rune diff rather than static TUI redraws).
	if w.state.Status == "counting" {
		if !chunkMaybeHasErrorHint(raw) && w.cfg.QuietActivityRunes > 0 {
			curScreenText := w.screen.normalizedVisibleText()
			if netAddedRunes(w.countingStartScreenText, curScreenText) >= w.cfg.QuietActivityRunes {
				gen := w.gen
				w.mu.Unlock()
				w.cancelCountdownAsRecovered(gen)
				return
			}
		}
		w.mu.Unlock()
		return
	}

	now := w.now()
	// Throttle full-screen scans unless the chunk contains a likely error keyword.
	// Schedule a tail scan so split chunks followed by silence are never missed.
	if !chunkMaybeHasErrorHint(raw) && now.Sub(w.lastScanAt) < 250*time.Millisecond {
		w.scheduleDeferredScanLocked(280 * time.Millisecond)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	w.evaluateScreen(false)
}

func (w *autoRetryWatcher) cancelCountdownAsRecovered(gen uint64) {
	w.mu.Lock()
	if w.closed || w.gen != gen || w.state.Status != "counting" {
		w.mu.Unlock()
		return
	}
	w.gen++
	w.stopTimersLocked()
	count, sig := w.screen.ScanError(autoRetryErrorPattern)
	w.baselineCount = count
	w.baselineSig = sig
	if sig != "" {
		w.lastHandledSig = sig
		w.lastHandledAt = w.now()
	}
	w.busyDeferCount = 0
	w.countingStartScreenText = ""
	w.state = AutoRetryState{
		Status:      "idle",
		MaxAttempts: w.cfg.MaxAttempts,
	}
	st := w.state
	cb := w.onStateChange
	w.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

func (w *autoRetryWatcher) evaluateScreen(fromDeferred bool) {
	w.mu.Lock()
	if w.closed || w.state.Status == "counting" {
		w.mu.Unlock()
		return
	}
	now := w.now()
	w.lastScanAt = now

	count, sig := w.screen.ScanError(autoRetryErrorPattern)

	// If screen was cleared or old errors scrolled off, lower baseline accordingly,
	// while keeping lastHandledSig intact so TUI page switches / full redraws that bring
	// the same old error back into view never re-trigger auto-retry.
	if count < w.baselineCount {
		if w.baselineSig != "" {
			w.lastHandledSig = w.baselineSig
			w.lastHandledAt = now
		}
		w.baselineCount = count
		if count == 0 {
			w.baselineSig = ""
		} else {
			w.baselineSig = sig
		}
		w.mu.Unlock()
		return
	}

	// During resize reflow grace window, refresh baseline signature without triggering.
	if now.Before(w.resizeGraceUntil) {
		if count <= w.baselineCount {
			w.baselineSig = sig
			if sig != "" {
				w.lastHandledSig = sig
				w.lastHandledAt = now
			}
			w.mu.Unlock()
			return
		}
		if !fromDeferred {
			w.scheduleDeferredScanLocked(w.resizeGraceUntil.Sub(now) + 50*time.Millisecond)
		}
		w.mu.Unlock()
		return
	}

	// Post-send cooldown prevents echo/redraw immediately after sending retry prompt from re-triggering.
	if !w.lastRetrySentAt.IsZero() && now.Sub(w.lastRetrySentAt) < w.cfg.PostSendCooldown {
		if count > w.baselineCount || (count > 0 && sig != "" && sig != w.baselineSig) {
			// Fast failure happened during cooldown: schedule a recheck right after cooldown ends.
			rem := w.cfg.PostSendCooldown - now.Sub(w.lastRetrySentAt) + 50*time.Millisecond
			w.scheduleDeferredScanLocked(rem)
		}
		w.mu.Unlock()
		return
	}

	isNewError := false
	if count > 0 {
		if count > w.baselineCount {
			// Guard against screen clear -> redraw bringing the exact same old error(s) back (0 -> N).
			if w.baselineCount == 0 && sig != "" && sig == w.lastHandledSig &&
				!w.lastHandledAt.IsZero() && now.Sub(w.lastHandledAt) < defaultHandledSigMemoryWindow {
				w.baselineCount = count
				w.baselineSig = sig
				w.mu.Unlock()
				return
			}
			isNewError = true
		} else if sig != "" && sig != w.baselineSig {
			isNewError = true
		}
	}
	if !isNewError {
		w.busyDeferCount = 0
		w.mu.Unlock()
		return
	}

	// Already exhausted attempts: absorb new baseline and stay stopped until user intervenes.
	if w.state.Status == "exhausted" {
		w.baselineCount = count
		w.baselineSig = sig
		if sig != "" {
			w.lastHandledSig = sig
			w.lastHandledAt = now
		}
		w.mu.Unlock()
		return
	}

	// Verify target process (agy.exe + echo + auth) and session busy state outside lock.
	targetCheck := w.isTargetActive
	busyCheck := w.isSessionBusy
	w.mu.Unlock()

	if targetCheck != nil && !targetCheck() {
		// Not agy.exe or terminal waiting for password/auth: absorb baseline immediately.
		w.mu.Lock()
		if !w.closed && (w.state.Status == "idle" || w.state.Status == "retrying") {
			w.baselineCount = count
			w.baselineSig = sig
			if sig != "" {
				w.lastHandledSig = sig
				w.lastHandledAt = w.now()
			}
			w.busyDeferCount = 0
		}
		w.mu.Unlock()
		return
	}

	if busyCheck != nil && busyCheck() {
		// Hook state may lag a real POST failure by ~1s (async hook write + cache).
		// Defer briefly a few times before absorbing so real POST failures aren't lost,
		// while truly busy sessions that stay running never trigger auto-retry.
		w.mu.Lock()
		if !w.closed && (w.state.Status == "idle" || w.state.Status == "retrying") {
			if w.deferredScanTimer != nil {
				// A deferred recheck is already pending; don't burn defer quota on burst chunks.
				w.mu.Unlock()
				return
			}
			if w.busyDeferCount < maxBusyDeferChecks {
				w.busyDeferCount++
				w.scheduleDeferredScanLocked(w.cfg.BusyDeferInterval)
			} else {
				w.baselineCount = count
				w.baselineSig = sig
				if sig != "" {
					w.lastHandledSig = sig
					w.lastHandledAt = w.now()
				}
				w.busyDeferCount = 0
			}
		}
		w.mu.Unlock()
		return
	}

	w.mu.Lock()
	if w.closed || !w.cfg.Enabled || w.state.Status == "counting" || w.state.Status == "exhausted" {
		w.mu.Unlock()
		return
	}
	// Re-verify after re-acquiring lock.
	count, sig = w.screen.ScanError(autoRetryErrorPattern)
	if count == 0 || (count <= w.baselineCount && sig == w.baselineSig) {
		w.mu.Unlock()
		return
	}

	w.baselineCount = count
	w.baselineSig = sig
	if sig != "" {
		w.lastHandledSig = sig
		w.lastHandledAt = w.now()
	}
	w.busyDeferCount = 0
	w.countingStartScreenText = w.screen.normalizedVisibleText()
	w.gen++
	gen := w.gen
	w.stopTimersLocked()

	if w.attempts >= w.cfg.MaxAttempts {
		w.state = AutoRetryState{
			Status:      "exhausted",
			Attempt:     w.attempts,
			MaxAttempts: w.cfg.MaxAttempts,
			Message:     fmt.Sprintf("agy 请求连续失败，已自动重试 %d/%d 次仍未恢复，已停止自动重试", w.attempts, w.cfg.MaxAttempts),
		}
		st := w.state
		w.mu.Unlock()
		if w.onStateChange != nil {
			w.onStateChange(st)
		}
		return
	}

	nextAttempt := w.attempts + 1
	delay := w.cfg.BaseDelay * time.Duration(nextAttempt) // Linear backoff
	delaySec := int(delay / time.Second)
	if delaySec < 1 {
		delaySec = 1
	}
	tickInterval := w.cfg.TickInterval
	stopCh := make(chan struct{})
	w.stopCountdown = stopCh
	w.state = AutoRetryState{
		Status:       "counting",
		Attempt:      nextAttempt,
		MaxAttempts:  w.cfg.MaxAttempts,
		DelaySec:     delaySec,
		RemainingSec: delaySec,
		Message:      fmt.Sprintf("检测到 agy 请求失败，%ds 后自动重试（第 %d/%d 次，按键可取消）", delaySec, nextAttempt, w.cfg.MaxAttempts),
	}
	st := w.state
	w.mu.Unlock()

	if w.onStateChange != nil {
		w.onStateChange(st)
	}
	go w.runCountdown(gen, nextAttempt, delaySec, tickInterval, stopCh)
}

func (w *autoRetryWatcher) runCountdown(gen uint64, attempt int, totalSec int, tickInterval time.Duration, stopCh <-chan struct{}) {
	if tickInterval <= 0 {
		tickInterval = time.Second
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	rem := totalSec
	for rem > 0 {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			w.mu.Lock()
			targetCheck := w.isTargetActive
			busyCheck := w.isSessionBusy
			w.mu.Unlock()
			// Re-check target/busy state during countdown: if agy resumed running or entered review,
			// abort countdown immediately instead of waiting until 0.
			if (targetCheck != nil && !targetCheck()) || (busyCheck != nil && busyCheck()) {
				w.cancelCountdownAsRecovered(gen)
				return
			}
			rem--
			if rem <= 0 {
				w.executeRetry(gen, attempt)
				return
			}
			w.mu.Lock()
			if w.closed || !w.cfg.Enabled || w.gen != gen || w.state.Status != "counting" {
				w.mu.Unlock()
				return
			}
			w.state.RemainingSec = rem
			w.state.Message = fmt.Sprintf("检测到 agy 请求失败，%ds 后自动重试（第 %d/%d 次，按键可取消）", rem, attempt, w.cfg.MaxAttempts)
			st := w.state
			w.mu.Unlock()

			if w.onStateChange != nil {
				w.onStateChange(st)
			}
		}
	}
}

func (w *autoRetryWatcher) SetAtomicSendHook(fn func(prompt []byte, enterDelay time.Duration, enter []byte) error) {
	w.mu.Lock()
	w.atomicSendFn = fn
	w.mu.Unlock()
}

func (w *autoRetryWatcher) executeRetry(gen uint64, attempt int) {
	w.mu.Lock()
	reloader := w.configReloader
	targetCheck := w.isTargetActive
	busyCheck := w.isSessionBusy
	w.mu.Unlock()

	if reloader != nil {
		// Force bypass 2s TTL cache right before injecting "继续" so an emergency disable
		// toggled during the final seconds of countdown always takes effect immediately.
		w.ApplyConfig(reloader(true))
	}
	if (targetCheck != nil && !targetCheck()) || (busyCheck != nil && busyCheck()) {
		w.cancelCountdownAsRecovered(gen)
		return
	}

	w.mu.Lock()
	if w.closed || !w.cfg.Enabled || w.gen != gen {
		w.mu.Unlock()
		return
	}
	w.attempts = attempt
	w.lastRetrySentAt = w.now()
	count, sig := w.screen.ScanError(autoRetryErrorPattern)
	w.baselineCount = count
	w.baselineSig = sig
	// Clear remembered redraw sig for a fresh retry attempt, while keeping baselineCount/Sig.
	w.lastHandledSig = ""
	w.lastHandledAt = time.Time{}
	w.busyDeferCount = 0
	w.countingStartScreenText = ""

	w.stopTimersLocked()
	resetCh := make(chan struct{})
	w.stopResetTimer = resetCh

	w.state = AutoRetryState{
		Status:      "retrying",
		Attempt:     attempt,
		MaxAttempts: w.cfg.MaxAttempts,
		Message:     fmt.Sprintf("已发送第 %d/%d 次自动重试指令，等待响应...", attempt, w.cfg.MaxAttempts),
	}
	st := w.state
	prompt := w.cfg.Prompt
	enterDelay := w.cfg.EnterDelay
	sendFn := w.sendInput
	atomicSend := w.atomicSendFn
	resetWin := w.cfg.SuccessResetWindow
	w.mu.Unlock()

	if w.onStateChange != nil {
		w.onStateChange(st)
	}

	// Abort before writing if user input already cancelled this retry generation.
	select {
	case <-resetCh:
		return
	default:
	}

	// Send retry prompt text + CR as an atomic unit so user input cannot interleave or strand "继续".
	if atomicSend != nil {
		_ = atomicSend([]byte(prompt), enterDelay, []byte("\r"))
	} else if sendFn != nil {
		if err := sendFn([]byte(prompt)); err == nil {
			if enterDelay > 0 {
				select {
				case <-resetCh:
					// Prompt bytes were already written; submit CR immediately rather than leaving stray text.
				case <-time.After(enterDelay):
				}
			}
			_ = sendFn([]byte("\r"))
		}
	}

	// If no new error occurs within SuccessResetWindow, consider the retry recovered and reset streak.
	if resetWin > 0 {
		go func() {
			timer := time.NewTimer(resetWin)
			defer timer.Stop()
			select {
			case <-resetCh:
				return
			case <-timer.C:
				w.mu.Lock()
				if w.closed || w.gen != gen || w.state.Status != "retrying" {
					w.mu.Unlock()
					return
				}
				w.attempts = 0
				c, s := w.screen.ScanError(autoRetryErrorPattern)
				w.baselineCount = c
				w.baselineSig = s
				w.state = AutoRetryState{
					Status:      "idle",
					MaxAttempts: w.cfg.MaxAttempts,
				}
				idleSt := w.state
				w.mu.Unlock()
				if w.onStateChange != nil {
					w.onStateChange(idleSt)
				}
			}
		}()
	}
}

func chunkMaybeHasErrorHint(raw []byte) bool {
	// Fast ASCII case-insensitive hint check to trigger immediate scan on chunks containing key tokens.
	lower := bytes.ToLower(raw)
	return bytes.Contains(lower, []byte("post")) ||
		bytes.Contains(lower, []byte("failed")) ||
		bytes.Contains(lower, []byte("executor")) ||
		bytes.Contains(lower, []byte("generating"))
}

func isSpinnerOrBoxRune(r rune) bool {
	if r >= 0x2800 && r <= 0x28FF { // Braille spinners (⠋⠙⠹...)
		return true
	}
	if r >= 0x2500 && r <= 0x257F { // Box drawing
		return true
	}
	if r >= 0x2580 && r <= 0x259F { // Block elements
		return true
	}
	switch r {
	case '◐', '◓', '◑', '◒', '✶', '✻', '✽', '✢', '⟳', '⏳', '🔄':
		return true
	}
	return false
}

func truncateSigRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// normalizedVisibleText flattens visible screen lines with volatile spinner/timer tokens
// stripped so static TUI footer redraws produce zero diff while real streaming prose grows.
func (s *vtTextScreen) normalizedVisibleText() string {
	var b strings.Builder
	for _, row := range s.lines {
		cl := cleanLineForMatch(s.rowToString(row))
		if cl == "" {
			continue
		}
		norm := normalizeContextLineForSig(strings.ToLower(cl))
		if norm == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(norm)
	}
	return b.String()
}

// netAddedRunes counts rune characters on lines present in afterText that were not present
// in beforeText (order-insensitive line multiset diff), ignoring identical static redraws.
func netAddedRunes(beforeText, afterText string) int {
	if afterText == "" || beforeText == afterText {
		return 0
	}
	beforeLines := make(map[string]int)
	for _, line := range strings.Split(beforeText, "\n") {
		if line != "" {
			beforeLines[line]++
		}
	}
	added := 0
	for _, line := range strings.Split(afterText, "\n") {
		if line == "" {
			continue
		}
		if c := beforeLines[line]; c > 0 {
			beforeLines[line] = c - 1
			continue
		}
		added += utf8.RuneCountInString(line)
	}
	return added
}

// runeDisplayWidth returns terminal cell width (0, 1, or 2) for r so CJK/fullwidth lines
// stay column-aligned during TUI cursor positioning.
func runeDisplayWidth(r rune) int {
	if r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if r >= 0x1100 &&
		(r <= 0x115F ||
			r == 0x2329 || r == 0x232A ||
			(r >= 0x2E80 && r <= 0xA4CF && r != 0x303F) ||
			(r >= 0xAC00 && r <= 0xD7A3) ||
			(r >= 0xF900 && r <= 0xFAFF) ||
			(r >= 0xFE10 && r <= 0xFE19) ||
			(r >= 0xFE30 && r <= 0xFE6F) ||
			(r >= 0xFF00 && r <= 0xFF60) ||
			(r >= 0xFFE0 && r <= 0xFFE6) ||
			(r >= 0x1F300 && r <= 0x1FAFF) ||
			(r >= 0x20000 && r <= 0x3FFFD)) {
		return 2
	}
	return 1
}

// isMeaningfulUserInput returns true if raw contains actual keyboard input from the user,
// filtering out terminal focus events (ESC[I / ESC[O), mouse reports, DSR/DA responses, and OSC replies.
func isMeaningfulUserInput(raw []byte) bool {
	i := 0
	n := len(raw)
	for i < n {
		if raw[i] != 0x1b {
			return true
		}
		if i+1 >= n {
			// Standalone ESC key pressed by user.
			return true
		}
		next := raw[i+1]
		if next == '[' {
			if i+2 < n && (raw[i+2] == 'I' || raw[i+2] == 'O') {
				// FocusIn / FocusOut
				i += 3
				continue
			}
			if i+2 < n && raw[i+2] == 'M' && i+5 < n {
				// X10 mouse report: ESC [ M Cb Cx Cy
				i += 6
				continue
			}
			// Scan CSI sequence
			j := i + 2
			for j < n && raw[j] >= 0x30 && raw[j] <= 0x3F {
				j++
			}
			paramEnd := j
			for j < n && raw[j] >= 0x20 && raw[j] <= 0x2F {
				j++
			}
			if j < n && raw[j] >= 0x40 && raw[j] <= 0x7E {
				final := raw[j]
				params := raw[i+2 : paramEnd]
				// SGR mouse: ESC [ < ... M/m
				if (final == 'M' || final == 'm') && len(params) > 0 && params[0] == '<' {
					i = j + 1
					continue
				}
				// DSR cursor position response: ESC [ digits ; digits R
				if final == 'R' && isDigitsAndSemicolon(params) {
					i = j + 1
					continue
				}
				// DA1 / DA2 response: ESC [ ? ... c or ESC [ > ... c
				if final == 'c' && len(params) > 0 && (params[0] == '?' || params[0] == '>') {
					i = j + 1
					continue
				}
			}
			// Any other CSI (arrow keys, Home/End, PageUp/Down, etc.) is real user input.
			return true
		}
		if next == ']' {
			// OSC reply (e.g. color report ESC ] 10;rgb:... BEL/ST)
			j := i + 2
			for j < n {
				if raw[j] == 0x07 {
					j++
					break
				}
				if raw[j] == 0x1b && j+1 < n && raw[j+1] == '\\' {
					j += 2
					break
				}
				j++
			}
			if bytes.HasPrefix(raw[i+2:], []byte("10;")) ||
				bytes.HasPrefix(raw[i+2:], []byte("11;")) ||
				bytes.HasPrefix(raw[i+2:], []byte("12;")) {
				i = j
				continue
			}
			return true
		}
		// Alt+<key> or other ESC sequence pressed by user.
		return true
	}
	return false
}

func isDigitsAndSemicolon(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	hasSemi := false
	for _, c := range b {
		if c == ';' {
			hasSemi = true
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return hasSemi
}

// vtTextScreen is a lightweight 2D character grid tracker for ConPTY VT streams.
// It resolves cursor positioning, line wraps, clears, and alt-screen switches so error
// detection works reliably on full-screen TUIs without false positives from redraws.
type vtTextScreen struct {
	cols, rows       int
	curRow           int
	curCol           int
	pendingWrap      bool
	savedRow         int
	savedCol         int
	savedPendingWrap bool
	scrollTop        int
	scrollBottom     int

	lines      [][]rune
	scrollback []string

	altActive       bool
	mainLines       [][]rune
	mainRow         int
	mainCol         int
	mainPendingWrap bool
	mainScrollbk    []string

	// VT parser state: 0=ground, 1=ESC, 2=CSI, 3=OSC, 4=OSC_ESC, 5=DCS/APC/PM, 6=DCS_ESC
	pState  int
	csiBuf  []byte
	utf8Buf [4]byte
	utf8Len int
}

const maxScreenScrollback = 32

func newVTTextScreen(cols, rows int) *vtTextScreen {
	if cols < minTerminalCols {
		cols = 120
	} else if cols > maxTerminalCols {
		cols = maxTerminalCols
	}
	if rows < minTerminalRows {
		rows = 40
	} else if rows > maxTerminalRows {
		rows = maxTerminalRows
	}
	s := &vtTextScreen{
		cols:         cols,
		rows:         rows,
		scrollTop:    0,
		scrollBottom: rows - 1,
	}
	s.lines = makeScreenGrid(rows, cols)
	return s
}

func makeScreenGrid(rows, cols int) [][]rune {
	g := make([][]rune, rows)
	for i := range g {
		g[i] = make([]rune, cols)
		for j := range g[i] {
			g[i][j] = ' '
		}
	}
	return g
}

func (s *vtTextScreen) Resize(cols, rows int) {
	cols, rows = clampTerminalSize(cols, rows)
	if cols == s.cols && rows == s.rows {
		return
	}
	resizeGrid := func(old [][]rune) [][]rune {
		g := makeScreenGrid(rows, cols)
		minR := len(old)
		if rows < minR {
			minR = rows
		}
		for r := 0; r < minR; r++ {
			minC := len(old[r])
			if cols < minC {
				minC = cols
			}
			copy(g[r][:minC], old[r][:minC])
			// If narrowing split a 2-cell wide rune right at the new right margin, clear the orphaned lead half.
			if minC > 0 && minC < len(old[r]) && old[r][minC] == wideContinuationRune {
				g[r][minC-1] = ' '
			}
		}
		return g
	}
	s.lines = resizeGrid(s.lines)
	if s.mainLines != nil {
		s.mainLines = resizeGrid(s.mainLines)
	}
	s.cols = cols
	s.rows = rows
	s.scrollTop = 0
	s.scrollBottom = rows - 1
	s.pendingWrap = false
	if s.curRow >= rows {
		s.curRow = rows - 1
	}
	if s.curCol >= cols {
		s.curCol = cols - 1
	}
}

func (s *vtTextScreen) Feed(raw []byte) {
	for _, b := range raw {
		switch s.pState {
		case 0: // ground
			if b == 0x1b {
				s.utf8Len = 0
				s.pState = 1
				continue
			}
			s.handleGroundByte(b)
		case 1: // saw ESC
			switch b {
			case '[':
				s.csiBuf = s.csiBuf[:0]
				s.pState = 2
			case ']':
				s.pState = 3
			case 'P', '^', '_':
				s.pState = 5
			case 'c': // RIS full reset
				s.lines = makeScreenGrid(s.rows, s.cols)
				s.scrollback = nil
				s.curRow, s.curCol = 0, 0
				s.pendingWrap = false
				s.scrollTop, s.scrollBottom = 0, s.rows-1
				s.altActive = false
				s.mainLines = nil
				s.pState = 0
			case '7': // DECSC
				s.savedRow, s.savedCol = s.curRow, s.curCol
				s.savedPendingWrap = s.pendingWrap
				s.pState = 0
			case '8': // DECRC
				s.curRow, s.curCol = clampInt(s.savedRow, 0, s.rows-1), clampInt(s.savedCol, 0, s.cols-1)
				s.pendingWrap = s.savedPendingWrap
				s.pState = 0
			case 'M': // Reverse index
				s.pendingWrap = false
				if s.curRow == s.scrollTop {
					s.scrollDown(1)
				} else if s.curRow > 0 {
					s.curRow--
				}
				s.pState = 0
			case '(', ')', '*', '+':
				// 3-byte charset designation; ignore next byte by staying simple via state 7
				s.pState = 7
			default:
				s.pState = 0
			}
		case 2: // CSI
			if b >= 0x40 && b <= 0x7E {
				s.handleCSI(s.csiBuf, b)
				s.csiBuf = s.csiBuf[:0]
				s.pState = 0
			} else if len(s.csiBuf) < 128 {
				s.csiBuf = append(s.csiBuf, b)
			} else {
				s.csiBuf = s.csiBuf[:0]
				s.pState = 0
			}
		case 3: // OSC
			if b == 0x07 {
				s.pState = 0
			} else if b == 0x1b {
				s.pState = 4
			}
		case 4: // OSC saw ESC
			if b == '\\' {
				s.pState = 0
			} else if b != 0x1b {
				s.pState = 3
			}
		case 5: // DCS/APC/PM
			if b == 0x1b {
				s.pState = 6
			}
		case 6: // DCS saw ESC
			if b == '\\' {
				s.pState = 0
			} else if b != 0x1b {
				s.pState = 5
			}
		case 7: // single trailing byte after ESC ( ) * +
			s.pState = 0
		}
	}
}

func (s *vtTextScreen) handleGroundByte(b byte) {
	if b < 0x20 {
		s.utf8Len = 0
		switch b {
		case '\r':
			s.curCol = 0
			s.pendingWrap = false
		case '\n', 0x0b, 0x0c:
			s.pendingWrap = false
			s.lineFeed()
		case '\b':
			if s.pendingWrap {
				// Clear pending-wrap and step one column left (from cols-1 to cols-2).
				s.pendingWrap = false
				if s.curCol > 0 {
					s.curCol--
				}
			} else if s.curCol > 0 {
				s.curCol--
			}
		case '\t':
			s.pendingWrap = false
			nextTab := ((s.curCol / 8) + 1) * 8
			if nextTab >= s.cols {
				nextTab = s.cols - 1
			}
			s.curCol = nextTab
		}
		return
	}
	if b == 0x7f {
		s.utf8Len = 0
		return
	}
	if b < 0x80 {
		s.utf8Len = 0
		s.putRune(rune(b))
		return
	}
	// Multi-byte UTF-8 assembly across chunk boundaries
	if (b & 0xC0) != 0x80 {
		// Leading byte
		s.utf8Buf[0] = b
		s.utf8Len = 1
		return
	}
	if s.utf8Len == 0 || s.utf8Len >= 4 {
		s.utf8Len = 0
		return
	}
	s.utf8Buf[s.utf8Len] = b
	s.utf8Len++
	if utf8.FullRune(s.utf8Buf[:s.utf8Len]) {
		r, _ := utf8.DecodeRune(s.utf8Buf[:s.utf8Len])
		s.utf8Len = 0
		if r != utf8.RuneError {
			s.putRune(r)
		}
	}
}

func (s *vtTextScreen) putRune(r rune) {
	w := runeDisplayWidth(r)
	if w == 0 {
		return
	}
	if s.curRow < 0 {
		s.curRow = 0
	}
	if s.curRow >= s.rows {
		s.curRow = s.rows - 1
	}
	if s.pendingWrap {
		s.pendingWrap = false
		s.curCol = 0
		s.lineFeed()
	}
	if s.curCol >= s.cols || (w == 2 && s.curCol+1 >= s.cols) {
		if s.curCol < s.cols {
			s.clearCellOverlap(s.curRow, s.curCol)
			s.lines[s.curRow][s.curCol] = ' '
		}
		s.curCol = 0
		s.lineFeed()
	}
	s.clearCellOverlap(s.curRow, s.curCol)
	s.lines[s.curRow][s.curCol] = r
	if w == 2 && s.curCol+1 < s.cols {
		s.clearCellOverlap(s.curRow, s.curCol+1)
		s.lines[s.curRow][s.curCol+1] = wideContinuationRune
	}
	if s.curCol+w >= s.cols {
		// Delayed wrap (VT100/xterm): keep cursor on last column and defer lineFeed
		// until the next printable character arrives, preventing extra blank lines on exact-width + CRLF.
		s.curCol = s.cols - 1
		s.pendingWrap = true
	} else {
		s.curCol += w
	}
}

func (s *vtTextScreen) clearCellOverlap(row, col int) {
	if row < 0 || row >= s.rows || col < 0 || col >= s.cols {
		return
	}
	if s.lines[row][col] == wideContinuationRune && col > 0 {
		s.lines[row][col-1] = ' '
	} else if col+1 < s.cols && s.lines[row][col+1] == wideContinuationRune {
		s.lines[row][col+1] = ' '
	}
}

// clearRowRange blanks cells [startCol, endCol) on row while clearing any wide-char
// partner cells at the left/right boundaries so no orphaned wide rune or continuation remains.
func (s *vtTextScreen) clearRowRange(row, startCol, endCol int) {
	if row < 0 || row >= s.rows {
		return
	}
	if startCol < 0 {
		startCol = 0
	}
	if endCol > s.cols {
		endCol = s.cols
	}
	if startCol >= endCol {
		return
	}
	s.clearCellOverlap(row, startCol)
	s.clearCellOverlap(row, endCol-1)
	for c := startCol; c < endCol; c++ {
		s.lines[row][c] = ' '
	}
}

func (s *vtTextScreen) insertLines(n int) {
	if n <= 0 || s.curRow < s.scrollTop || s.curRow > s.scrollBottom {
		return
	}
	maxN := s.scrollBottom - s.curRow + 1
	if n > maxN {
		n = maxN
	}
	copy(s.lines[s.curRow+n:s.scrollBottom+1], s.lines[s.curRow:s.scrollBottom+1-n])
	for r := s.curRow; r < s.curRow+n; r++ {
		s.lines[r] = make([]rune, s.cols)
		for c := range s.lines[r] {
			s.lines[r][c] = ' '
		}
	}
	s.curCol = 0
	s.pendingWrap = false
}

func (s *vtTextScreen) deleteLines(n int) {
	if n <= 0 || s.curRow < s.scrollTop || s.curRow > s.scrollBottom {
		return
	}
	maxN := s.scrollBottom - s.curRow + 1
	if n > maxN {
		n = maxN
	}
	copy(s.lines[s.curRow:s.scrollBottom+1-n], s.lines[s.curRow+n:s.scrollBottom+1])
	for r := s.scrollBottom + 1 - n; r <= s.scrollBottom; r++ {
		s.lines[r] = make([]rune, s.cols)
		for c := range s.lines[r] {
			s.lines[r][c] = ' '
		}
	}
	s.curCol = 0
	s.pendingWrap = false
}

func (s *vtTextScreen) rowToString(row []rune) string {
	var b strings.Builder
	b.Grow(len(row))
	for _, r := range row {
		if r == wideContinuationRune {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimRight(b.String(), " ")
}

func (s *vtTextScreen) lineFeed() {
	if s.curRow == s.scrollBottom {
		s.scrollUp(1)
		return
	}
	if s.curRow+1 < s.rows {
		s.curRow++
	}
}

func (s *vtTextScreen) scrollUp(n int) {
	if n <= 0 {
		return
	}
	top, bot := s.scrollTop, s.scrollBottom
	if top < 0 || bot >= s.rows || top > bot {
		top, bot = 0, s.rows-1
	}
	regionRows := bot - top + 1
	if n > regionRows {
		n = regionRows
	}
	if !s.altActive && top == 0 {
		for i := 0; i < n; i++ {
			lineStr := s.rowToString(s.lines[top+i])
			if lineStr != "" {
				s.scrollback = append(s.scrollback, lineStr)
				if len(s.scrollback) > maxScreenScrollback {
					s.scrollback = s.scrollback[len(s.scrollback)-maxScreenScrollback:]
				}
			}
		}
	}
	copy(s.lines[top:bot+1-n], s.lines[top+n:bot+1])
	for i := bot + 1 - n; i <= bot; i++ {
		s.lines[i] = make([]rune, s.cols)
		for j := range s.lines[i] {
			s.lines[i][j] = ' '
		}
	}
}

func (s *vtTextScreen) scrollDown(n int) {
	if n <= 0 {
		return
	}
	top, bot := s.scrollTop, s.scrollBottom
	if top < 0 || bot >= s.rows || top > bot {
		top, bot = 0, s.rows-1
	}
	regionRows := bot - top + 1
	if n > regionRows {
		n = regionRows
	}
	copy(s.lines[top+n:bot+1], s.lines[top:bot+1-n])
	for i := top; i < top+n; i++ {
		s.lines[i] = make([]rune, s.cols)
		for j := range s.lines[i] {
			s.lines[i][j] = ' '
		}
	}
}

func (s *vtTextScreen) enterAltScreen() {
	if s.altActive {
		return
	}
	s.mainLines = s.lines
	s.mainRow = s.curRow
	s.mainCol = s.curCol
	s.mainPendingWrap = s.pendingWrap
	s.mainScrollbk = s.scrollback
	s.altActive = true
	s.lines = makeScreenGrid(s.rows, s.cols)
	s.scrollback = nil
	s.curRow, s.curCol = 0, 0
	s.pendingWrap = false
	s.scrollTop, s.scrollBottom = 0, s.rows-1
}

func (s *vtTextScreen) exitAltScreen() {
	if !s.altActive {
		return
	}
	s.altActive = false
	s.scrollTop, s.scrollBottom = 0, s.rows-1
	if s.mainLines != nil {
		s.lines = s.mainLines
		s.curRow = clampInt(s.mainRow, 0, s.rows-1)
		s.curCol = clampInt(s.mainCol, 0, s.cols-1)
		s.pendingWrap = s.mainPendingWrap
		s.scrollback = s.mainScrollbk
		s.mainLines = nil
		s.mainScrollbk = nil
	} else {
		s.lines = makeScreenGrid(s.rows, s.cols)
		s.curRow, s.curCol = 0, 0
		s.pendingWrap = false
	}
}

func (s *vtTextScreen) handleCSI(params []byte, final byte) {
	pStr := string(params)
	// Private mode set/reset (Alt screen)
	if strings.HasPrefix(pStr, "?") && (final == 'h' || final == 'l') {
		parts := strings.Split(pStr[1:], ";")
		for _, p := range parts {
			if p == "1049" || p == "47" || p == "1047" {
				if final == 'h' {
					s.enterAltScreen()
				} else {
					s.exitAltScreen()
				}
			}
		}
		return
	}
	// Ignore other private/intermediate CSI sequences
	if len(pStr) > 0 && (pStr[0] == '?' || pStr[0] == '>' || pStr[0] == '!' || pStr[0] == '=') {
		return
	}

	arg := func(idx, def int) int {
		if pStr == "" {
			return def
		}
		parts := strings.Split(pStr, ";")
		if idx >= len(parts) || parts[idx] == "" {
			return def
		}
		v, err := strconv.Atoi(parts[idx])
		if err != nil || v <= 0 {
			return def
		}
		return v
	}
	argZero := func(idx int) int {
		if pStr == "" {
			return 0
		}
		parts := strings.Split(pStr, ";")
		if idx >= len(parts) || parts[idx] == "" {
			return 0
		}
		v, err := strconv.Atoi(parts[idx])
		if err != nil || v < 0 {
			return 0
		}
		return v
	}

	switch final {
	case 'H', 'f': // CUP
		r := arg(0, 1) - 1
		c := arg(1, 1) - 1
		s.curRow = clampInt(r, 0, s.rows-1)
		s.curCol = clampInt(c, 0, s.cols-1)
		s.pendingWrap = false
	case 'A': // CUU
		s.curRow = clampInt(s.curRow-arg(0, 1), 0, s.rows-1)
		s.pendingWrap = false
	case 'B': // CUD
		s.curRow = clampInt(s.curRow+arg(0, 1), 0, s.rows-1)
		s.pendingWrap = false
	case 'C': // CUF
		s.curCol = clampInt(s.curCol+arg(0, 1), 0, s.cols-1)
		s.pendingWrap = false
	case 'D': // CUB
		s.curCol = clampInt(s.curCol-arg(0, 1), 0, s.cols-1)
		s.pendingWrap = false
	case 'E': // CNL
		s.curRow = clampInt(s.curRow+arg(0, 1), 0, s.rows-1)
		s.curCol = 0
		s.pendingWrap = false
	case 'F': // CPL
		s.curRow = clampInt(s.curRow-arg(0, 1), 0, s.rows-1)
		s.curCol = 0
		s.pendingWrap = false
	case 'G', '`': // CHA
		s.curCol = clampInt(arg(0, 1)-1, 0, s.cols-1)
		s.pendingWrap = false
	case 'd': // VPA
		s.curRow = clampInt(arg(0, 1)-1, 0, s.rows-1)
		s.pendingWrap = false
	case 'J': // ED
		s.pendingWrap = false
		mode := argZero(0)
		switch mode {
		case 0:
			s.clearRowRange(s.curRow, s.curCol, s.cols)
			for r := s.curRow + 1; r < s.rows; r++ {
				for c := 0; c < s.cols; c++ {
					s.lines[r][c] = ' '
				}
			}
		case 1:
			for r := 0; r < s.curRow; r++ {
				for c := 0; c < s.cols; c++ {
					s.lines[r][c] = ' '
				}
			}
			s.clearRowRange(s.curRow, 0, s.curCol+1)
		case 2, 3:
			s.lines = makeScreenGrid(s.rows, s.cols)
			if mode == 3 {
				s.scrollback = nil
			}
		}
	case 'K': // EL
		s.pendingWrap = false
		mode := argZero(0)
		switch mode {
		case 0:
			s.clearRowRange(s.curRow, s.curCol, s.cols)
		case 1:
			s.clearRowRange(s.curRow, 0, s.curCol+1)
		case 2:
			for c := 0; c < s.cols; c++ {
				s.lines[s.curRow][c] = ' '
			}
		}
	case 'X': // ECH
		s.pendingWrap = false
		n := clampInt(arg(0, 1), 1, s.cols)
		s.clearRowRange(s.curRow, s.curCol, s.curCol+n)
	case 'L': // IL (Insert Lines)
		s.insertLines(arg(0, 1))
	case 'M': // DL (Delete Lines)
		s.deleteLines(arg(0, 1))
	case 'S': // SU
		s.scrollUp(arg(0, 1))
	case 'T': // SD
		s.scrollDown(arg(0, 1))
	case 'P': // DCH
		s.pendingWrap = false
		n := clampInt(arg(0, 1), 1, s.cols)
		row := s.lines[s.curRow]
		if s.curCol+n < s.cols {
			if row[s.curCol] == wideContinuationRune && s.curCol > 0 {
				row[s.curCol-1] = ' '
			}
			if row[s.curCol+n] == wideContinuationRune {
				row[s.curCol+n] = ' '
			}
			copy(row[s.curCol:], row[s.curCol+n:])
			for c := s.cols - n; c < s.cols; c++ {
				row[c] = ' '
			}
		} else {
			s.clearRowRange(s.curRow, s.curCol, s.cols)
		}
	case '@': // ICH
		s.pendingWrap = false
		n := clampInt(arg(0, 1), 1, s.cols)
		row := s.lines[s.curRow]
		if s.curCol+n < s.cols {
			if row[s.curCol] == wideContinuationRune {
				if s.curCol > 0 {
					row[s.curCol-1] = ' '
				}
				row[s.curCol] = ' '
			}
			if row[s.cols-n] == wideContinuationRune && s.cols-n > 0 {
				row[s.cols-n-1] = ' '
			}
			copy(row[s.curCol+n:], row[s.curCol:s.cols-n])
			for c := s.curCol; c < s.curCol+n; c++ {
				row[c] = ' '
			}
		} else {
			s.clearRowRange(s.curRow, s.curCol, s.cols)
		}
	case 's': // SCOSC
		s.savedRow, s.savedCol = s.curRow, s.curCol
		s.savedPendingWrap = s.pendingWrap
	case 'u': // SCORC
		s.curRow, s.curCol = clampInt(s.savedRow, 0, s.rows-1), clampInt(s.savedCol, 0, s.cols-1)
		s.pendingWrap = s.savedPendingWrap
	case 'r': // DECSTBM set top and bottom scroll margins
		top := arg(0, 1) - 1
		bot := arg(1, s.rows) - 1
		top = clampInt(top, 0, s.rows-1)
		bot = clampInt(bot, 0, s.rows-1)
		if top < bot {
			s.scrollTop = top
			s.scrollBottom = bot
		} else {
			s.scrollTop = 0
			s.scrollBottom = s.rows - 1
		}
		s.curRow, s.curCol = 0, 0
		s.pendingWrap = false
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func cleanLineForMatch(line string) string {
	// Trim outer box-drawing borders and collapse whitespace.
	trimmed := strings.TrimFunc(line, func(r rune) bool {
		if unicode.IsSpace(r) {
			return true
		}
		switch r {
		case '│', '┃', '┆', '┇', '┊', '┋', '║', '╭', '╮', '╯', '╰', '┌', '┐', '└', '┘', '─', '━', '═', '├', '┤', '┬', '┴', '┼':
			return true
		}
		return false
	})
	if trimmed == "" {
		return ""
	}
	fields := strings.Fields(trimmed)
	return strings.Join(fields, " ")
}

func isLikelyCodeLiteralErrorLine(lowerLine string) bool {
	if !strings.Contains(lowerLine, `"agent executor error`) &&
		!strings.Contains(lowerLine, `'agent executor error`) &&
		!strings.Contains(lowerLine, "`agent executor error") {
		return false
	}
	return strings.Contains(lowerLine, "=") ||
		strings.Contains(lowerLine, "const ") ||
		strings.Contains(lowerLine, "pattern") ||
		strings.Contains(lowerLine, "grep") ||
		strings.Contains(lowerLine, "rg ")
}

func normalizeContextLineForSig(lowerLine string) string {
	// Strip braille spinners & box drawing runes and normalize ticking timers (12s, 1m 23s, 00:12)
	// so live TUI status animations above an old error never destabilize its signature.
	var b strings.Builder
	b.Grow(len(lowerLine))
	for _, r := range lowerLine {
		if isSpinnerOrBoxRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(reTimerDurationToken.ReplaceAllString(b.String(), "<t>"))
	if cleaned == "" || cleaned == "<t>" {
		return ""
	}
	return strings.Join(strings.Fields(cleaned), " ")
}

// ScanError inspects the virtual screen (plus recent scrollback) for occurrences of pattern
// (assumed lowercase). It handles wrapped lines across narrow terminals and returns:
//   - count: number of distinct non-overlapping occurrences currently visible/recent
//   - latestSig: stable signature of the most recent occurrence based on preceding context + error line
func (s *vtTextScreen) ScanError(pattern string) (count int, latestSig string) {
	rawLines := make([]string, 0, len(s.scrollback)+len(s.lines))
	rawLines = append(rawLines, s.scrollback...)
	for _, r := range s.lines {
		rawLines = append(rawLines, s.rowToString(r))
	}

	type lineSpan struct {
		lower        string
		compactStart int
		compactEnd   int
	}
	spans := make([]lineSpan, 0, len(rawLines))
	var compact strings.Builder
	for _, rl := range rawLines {
		cl := cleanLineForMatch(rl)
		if cl == "" {
			continue
		}
		lo := strings.ToLower(cl)
		if isLikelyCodeLiteralErrorLine(lo) {
			continue
		}
		cStart := compact.Len()
		for i := 0; i < len(lo); i++ {
			if lo[i] != ' ' && lo[i] != '\t' {
				compact.WriteByte(lo[i])
			}
		}
		cEnd := compact.Len()
		spans = append(spans, lineSpan{
			lower:        lo,
			compactStart: cStart,
			compactEnd:   cEnd,
		})
	}
	if len(spans) == 0 {
		return 0, ""
	}

	// Match on whitespace-stripped lowercase stream so both normal lines and narrow-terminal
	// mid-word wraps are counted uniformly under one consistent coordinate space.
	compactPat := strings.ReplaceAll(pattern, " ", "")
	compactFull := compact.String()
	offset := 0
	lastStartPos := -1
	for {
		idx := strings.Index(compactFull[offset:], compactPat)
		if idx < 0 {
			break
		}
		pos := offset + idx
		count++
		lastStartPos = pos
		offset = pos + len(compactPat)
	}
	if count == 0 {
		return 0, ""
	}

	// Locate the first line containing lastStartPos.
	lineIdx := 0
	for i, sp := range spans {
		if lastStartPos >= sp.compactStart && lastStartPos < sp.compactEnd {
			lineIdx = i
			break
		}
		if lastStartPos < sp.compactStart {
			lineIdx = i
			break
		}
	}

	// Build stable signature from up to 2 preceding non-volatile lines + the error starting line itself.
	// Volatile spinner/timer tokens are normalized so TUI animations above an old error do not re-trigger.
	var prevParts []string
	for i := lineIdx - 1; i >= 0 && len(prevParts) < 2; i-- {
		p := normalizeContextLineForSig(spans[i].lower)
		if p == "" {
			continue
		}
		p = truncateSigRunes(p, 64)
		prevParts = append([]string{p}, prevParts...)
	}
	errLine := normalizeContextLineForSig(spans[lineIdx].lower)
	if errLine == "" {
		errLine = spans[lineIdx].lower
	}
	errLine = truncateSigRunes(errLine, 120)
	latestSig = strings.Join(prevParts, " | ") + " || " + errLine
	return count, latestSig
}

// SnapshotScreenLines returns visible lines (preserving trailing spaces trimmed per row),
// the 0-based cursor row index, and terminal column width.
func (s *vtTextScreen) SnapshotScreenLines() ([]string, int, int) {
	out := make([]string, len(s.lines))
	for i, row := range s.lines {
		out[i] = s.rowToString(row)
	}
	return out, s.curRow, s.cols
}

// SnapshotScreenLines safely snapshots the live VT screen lines for auth prompt detection.
func (w *autoRetryWatcher) SnapshotScreenLines() ([]string, int, int) {
	if w == nil {
		return nil, 0, 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.screen == nil {
		return nil, 0, 0
	}
	return w.screen.SnapshotScreenLines()
}

// broadcastRetryConfigReload notifies all live broker processes to hot-reload
// auto-retry-config.json immediately (best-effort, bounded concurrency and timeout).
func broadcastRetryConfigReload() {
	sessions := listLiveSessions()
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, sess := range sessions {
		if !sess.Info.AutoRetryCapable || sess.File.Addr == "" {
			continue
		}
		s := sess
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			conn, err := net.DialTimeout("tcp", s.File.Addr, 300*time.Millisecond)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(600 * time.Millisecond))
			authPayload, err := json.Marshal(authRequest{
				Token:  s.File.Token,
				NoSnap: true,
				NoOut:  true,
				Client: "retry-config-sync",
			})
			if err != nil {
				return
			}
			if err := writeFrame(conn, msgAuth, authPayload); err != nil {
				return
			}
			typ, _, err := readFrame(conn)
			if err != nil || typ != msgAuthOK {
				return
			}
			if err := writeFrame(conn, msgRetryCtrl, []byte("reload_config")); err != nil {
				return
			}
			// Wait for a msgPong barrier so the broker has definitely processed msgRetryCtrl
			// before the TCP connection closes.
			if err := writeFrame(conn, msgPing, nil); err != nil {
				return
			}
			for {
				t, _, rerr := readFrame(conn)
				if rerr != nil || t == msgPong {
					return
				}
			}
		}()
	}
	wg.Wait()
}
