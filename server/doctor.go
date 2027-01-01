package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	doctorStatusOK    = "ok"
	doctorStatusWarn  = "warn"
	doctorStatusError = "error"

	doctorRiskSafe    = "safe"
	doctorRiskConfirm = "confirm"

	doctorCheckDaemonRuntime   = "daemon_runtime"
	doctorCheckNetworkRelay    = "network_relay"
	doctorCheckHooksAndGuards  = "hooks_and_guards"
	doctorCheckVoicePipeline   = "voice_pipeline"
	doctorCheckTerminalAndDisk = "terminal_and_cache"

	doctorFixPruneOldBackups   = "prune_old_backups"
	doctorFixReconnectRelay    = "reconnect_relay"
	doctorFixReinstallHooks    = "reinstall_hooks"
	doctorFixPruneStaleLocks   = "prune_stale_locks"
	doctorFixPruneDeadSessions = "prune_dead_sessions"
	doctorFixRestartDaemonTask = "restart_daemon_task"
	doctorFixAllSafe           = "all_safe"

	doctorCacheTTL          = 10 * time.Second
	doctorDefaultItemBudget = 1500 * time.Millisecond
	doctorDefaultTotalCap   = 3000 * time.Millisecond
	doctorDefaultFixBudget  = 5 * time.Second
	doctorMaxFixBodyBytes   = 4 * 1024
	doctorMaxBundleBytes    = 64 * 1024
	doctorVoiceTTSCacheTTL  = 60 * time.Second
)

// DoctorCheckItem represents one of the 5 standardized health checks rendered 1:1 by Web & Android.
type DoctorCheckItem struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Status      string         `json:"status"` // "ok" | "warn" | "error"
	Summary     string         `json:"summary"`
	Detail      string         `json:"detail"`
	Fixable     bool           `json:"fixable"`
	FixActionID string         `json:"fix_action_id"`
	FixLabel    string         `json:"fix_label"`
	FixRisk     string         `json:"fix_risk"` // "safe" | "confirm"
	DurationMs  int64          `json:"duration_ms"`
	Metrics     map[string]any `json:"metrics,omitempty"`
}

// DoctorReport is the standardized 5-item diagnostic report returned by GET /api/doctor and CLI.
type DoctorReport struct {
	OK            bool              `json:"ok"`
	OverallStatus string            `json:"overall_status"` // "ok" | "warn" | "error"
	GeneratedAtMs int64             `json:"generated_at_ms"`
	AppVersion    string            `json:"app_version"`
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	DurationMs    int64             `json:"duration_ms"`
	Checks        []DoctorCheckItem `json:"checks"`
}

type doctorFixRequest struct {
	ActionIDs         []string `json:"action_ids"`
	ConfirmHighImpact bool     `json:"confirm_high_impact"`
}

type DoctorFixResult struct {
	ActionID string `json:"action_id"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
	Code     string `json:"code,omitempty"`
}

type DoctorFixResponse struct {
	OK      bool              `json:"ok"`
	Results []DoctorFixResult `json:"results"`
	Report  DoctorReport      `json:"report"`
}

type doctorCheckSpec struct {
	id    string
	title string
	fn    func(ctx context.Context) DoctorCheckItem
}

type doctorEngine struct {
	mu           sync.Mutex
	cached       DoctorReport
	hasCache     bool
	cachedAt     time.Time
	cacheTTL     time.Duration
	itemTimeout  time.Duration
	totalTimeout time.Duration
	fixTimeout   time.Duration

	ttsCacheMu   sync.Mutex
	ttsCheckedAt time.Time
	ttsOK        bool
	ttsDetail    string

	mgr                  *agyManager
	stateDirFn           func() string
	binDirFn             func() string
	customChecks         map[string]func(ctx context.Context) DoctorCheckItem
	customFixes          map[string]func(ctx context.Context) (string, error)
	restartSvcFn         func(targetExe string) (bool, string)
	winDetachedRestartFn func(taskName string) error
	hasActiveLockFn      func() bool
	verifyHumanAuthFn    func(r *http.Request) bool
	reinstallFn          func(ctx context.Context) error
	relayReloadFn        func(ctx context.Context) error
	nowFn                func() time.Time
	voicePerfStore       *voicePerfStore
}

func newDoctorEngine(mgr *agyManager) *doctorEngine {
	var vp *voicePerfStore
	if mgr != nil && mgr.diag != nil {
		vp = mgr.diag.voicePerf
	}
	return &doctorEngine{
		cacheTTL:       doctorCacheTTL,
		itemTimeout:    doctorDefaultItemBudget,
		totalTimeout:   doctorDefaultTotalCap,
		fixTimeout:     doctorDefaultFixBudget,
		mgr:            mgr,
		stateDirFn:     stateRootDir,
		binDirFn:       defaultDoctorBinDir,
		voicePerfStore: vp,
		nowFn:          time.Now,
	}
}

func defaultDoctorBinDir() string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		return filepath.Dir(exe)
	}
	return ""
}

func (e *doctorEngine) now() time.Time {
	if e != nil && e.nowFn != nil {
		return e.nowFn()
	}
	return time.Now()
}

func (e *doctorEngine) stateDir() string {
	if e != nil && e.stateDirFn != nil {
		return e.stateDirFn()
	}
	return stateRootDir()
}

func (e *doctorEngine) binDir() string {
	if e != nil && e.binDirFn != nil {
		return e.binDirFn()
	}
	return defaultDoctorBinDir()
}

func doctorOrderedSpecs(e *doctorEngine) []doctorCheckSpec {
	specs := []doctorCheckSpec{
		{id: doctorCheckDaemonRuntime, title: "守护进程与自更新", fn: e.checkDaemonRuntime},
		{id: doctorCheckNetworkRelay, title: "网络与中转通道", fn: e.checkNetworkRelay},
		{id: doctorCheckHooksAndGuards, title: "Hook 与安全护栏", fn: e.checkHooksAndGuards},
		{id: doctorCheckVoicePipeline, title: "语音助手链路", fn: e.checkVoicePipeline},
		{id: doctorCheckTerminalAndDisk, title: "终端会话与缓存", fn: e.checkTerminalAndCache},
	}
	if len(e.customChecks) > 0 {
		for i := range specs {
			if fn, ok := e.customChecks[specs[i].id]; ok && fn != nil {
				specs[i].fn = fn
			}
		}
	}
	return specs
}

func computeOverallDoctorStatus(checks []DoctorCheckItem) string {
	overall := doctorStatusOK
	for _, c := range checks {
		switch c.Status {
		case doctorStatusError:
			return doctorStatusError
		case doctorStatusWarn:
			overall = doctorStatusWarn
		}
	}
	return overall
}

func cloneDoctorReport(rep DoctorReport) DoctorReport {
	cp := rep
	cp.Checks = make([]DoctorCheckItem, len(rep.Checks))
	for i, c := range rep.Checks {
		if len(c.Metrics) > 0 {
			m := make(map[string]any, len(c.Metrics))
			for k, v := range c.Metrics {
				m[k] = v
			}
			c.Metrics = m
		}
		cp.Checks[i] = c
	}
	return cp
}

// Run executes all 5 doctor checks concurrently with per-item 1.5s and overall 3.0s hard caps.
// Cached for 10s unless forceRefresh is true.
func (e *doctorEngine) Run(ctx context.Context, forceRefresh bool) DoctorReport {
	now := e.now()
	ttl := e.cacheTTL
	if ttl <= 0 {
		ttl = doctorCacheTTL
	}
	if !forceRefresh {
		e.mu.Lock()
		if e.hasCache && now.Sub(e.cachedAt) < ttl {
			cp := cloneDoctorReport(e.cached)
			e.mu.Unlock()
			return cp
		}
		e.mu.Unlock()
	}

	itemTimeout := e.itemTimeout
	if itemTimeout <= 0 {
		itemTimeout = doctorDefaultItemBudget
	}
	totalTimeout := e.totalTimeout
	if totalTimeout <= 0 {
		totalTimeout = doctorDefaultTotalCap
	}

	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	overallCtx, overallCancel := context.WithTimeout(ctx, totalTimeout)
	defer overallCancel()

	specs := doctorOrderedSpecs(e)
	results := make([]DoctorCheckItem, len(specs))

	type indexedRes struct {
		idx  int
		item DoctorCheckItem
	}
	resCh := make(chan indexedRes, len(specs))
	doneFlags := make([]bool, len(specs))

	for i, sp := range specs {
		idx := i
		spec := sp
		go func() {
			itemStart := time.Now()
			itemCtx, itemCancel := context.WithTimeout(overallCtx, itemTimeout)
			defer itemCancel()

			ch := make(chan DoctorCheckItem, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						ch <- DoctorCheckItem{
							ID:         spec.id,
							Title:      spec.title,
							Status:     doctorStatusWarn,
							Summary:    "检查项内部异常已隔离",
							Detail:     fmt.Sprintf("panic: %v", r),
							FixRisk:    doctorRiskSafe,
							DurationMs: time.Since(itemStart).Milliseconds(),
						}
					}
				}()
				it := spec.fn(itemCtx)
				if it.ID == "" {
					it.ID = spec.id
				}
				if it.Title == "" {
					it.Title = spec.title
				}
				if it.Status == "" {
					it.Status = doctorStatusOK
				}
				if it.FixRisk == "" {
					it.FixRisk = doctorRiskSafe
				}
				if it.DurationMs <= 0 {
					it.DurationMs = time.Since(itemStart).Milliseconds()
				}
				ch <- it
			}()

			select {
			case it := <-ch:
				resCh <- indexedRes{idx: idx, item: it}
			case <-itemCtx.Done():
				resCh <- indexedRes{
					idx: idx,
					item: DoctorCheckItem{
						ID:         spec.id,
						Title:      spec.title,
						Status:     doctorStatusWarn,
						Summary:    "检查超时（已跳过以防阻塞整体体检）",
						Detail:     fmt.Sprintf("exceeded %dms check budget", itemTimeout.Milliseconds()),
						FixRisk:    doctorRiskSafe,
						DurationMs: time.Since(itemStart).Milliseconds(),
					},
				}
			}
		}()
	}

	remaining := len(specs)
collectLoop:
	for remaining > 0 {
		select {
		case r := <-resCh:
			if !doneFlags[r.idx] {
				doneFlags[r.idx] = true
				results[r.idx] = r.item
				remaining--
			}
		case <-overallCtx.Done():
			break collectLoop
		}
	}

	for i, sp := range specs {
		if !doneFlags[i] {
			results[i] = DoctorCheckItem{
				ID:         sp.id,
				Title:      sp.title,
				Status:     doctorStatusWarn,
				Summary:    "检查超时（达到整体 3s 上限）",
				Detail:     fmt.Sprintf("exceeded %dms total doctor budget", totalTimeout.Milliseconds()),
				FixRisk:    doctorRiskSafe,
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
	}

	ver := strings.TrimSpace(currentVersion())
	if ver != "" && !strings.HasPrefix(ver, "v") {
		ver = "v" + ver
	}
	report := DoctorReport{
		OK:            true,
		OverallStatus: computeOverallDoctorStatus(results),
		GeneratedAtMs: e.now().UnixMilli(),
		AppVersion:    ver,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		DurationMs:    time.Since(start).Milliseconds(),
		Checks:        results,
	}

	e.mu.Lock()
	e.cached = cloneDoctorReport(report)
	e.hasCache = true
	e.cachedAt = e.now()
	e.mu.Unlock()
	return report
}

func (e *doctorEngine) InvalidateCache() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.hasCache = false
	e.mu.Unlock()
}

// --- 5 Built-in Health Checks ---

func probeDoctorWebHealth(ctx context.Context, info localWebInfo) bool {
	if info.Port <= 0 || info.Port >= 65536 {
		return false
	}
	hc, closeHC := doctorLocalHTTPClient(800 * time.Millisecond)
	defer closeHC()

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", info.Port)
	tok := strings.TrimSpace(info.Token)
	doProbe := func(path string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return 0, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}

	code, err := doProbe("/api/health")
	if err == nil && code == http.StatusOK {
		return true
	}
	// Backward compatibility: older web-daemon builds without /api/health return 404;
	// fall back to /api/sessions (aligned with self_update.go defaultProbeWebDaemonHealth).
	if err == nil && code == http.StatusNotFound {
		code2, err2 := doProbe("/api/sessions")
		if err2 == nil && code2 == http.StatusOK {
			return true
		}
	}
	return false
}

func (e *doctorEngine) checkDaemonRuntime(ctx context.Context) DoctorCheckItem {
	stDir := e.stateDir()
	binDir := e.binDir()
	item := DoctorCheckItem{
		ID:      doctorCheckDaemonRuntime,
		Title:   "守护进程与自更新",
		Status:  doctorStatusOK,
		FixRisk: doctorRiskSafe,
		Metrics: map[string]any{},
	}

	var details []string
	webInfo, hasWeb := discoverLocalWebInfoFromDir(stDir)
	healthOK := false
	if hasWeb {
		details = append(details, fmt.Sprintf("pid=%d listen=127.0.0.1:%d", webInfo.PID, webInfo.Port))
		healthOK = probeDoctorWebHealth(ctx, webInfo)
	}

	lkgCount := 0
	if _, err := os.Stat(filepath.Join(stDir, "updates", lkgMetaFileName)); err == nil {
		lkgCount = 1
	}
	staleOld := countStaleBackupFiles(binDir)
	item.Metrics["lkg_backup_count"] = lkgCount
	item.Metrics["stale_old_files"] = staleOld
	item.Metrics["daemon_online"] = hasWeb && healthOK

	switch {
	case !hasWeb || !healthOK:
		item.Status = doctorStatusError
		item.Summary = "web-daemon 未在线或健康检查未通过"
		if !hasWeb {
			details = append(details, "web.json missing or daemon PID exited")
		} else {
			details = append(details, "/api/health unreachable")
		}
		item.Fixable = true
		item.FixActionID = doctorFixRestartDaemonTask
		item.FixLabel = "通过系统服务重启守护"
		item.FixRisk = doctorRiskConfirm
	case staleOld > 0:
		item.Status = doctorStatusWarn
		item.Summary = fmt.Sprintf("守护在线，检测到 %d 个陈旧 .old/.prev 备份文件可清理", staleOld)
		details = append(details, fmt.Sprintf("stale_old_files=%d lkg=%d", staleOld, lkgCount))
		item.Fixable = true
		item.FixActionID = doctorFixPruneOldBackups
		item.FixLabel = "清理旧版本备份"
		item.FixRisk = doctorRiskSafe
	default:
		item.Summary = fmt.Sprintf("守护在线，已留存 %d 份 LKG 回滚备份", lkgCount)
	}
	item.Detail = strings.Join(details, " ")
	return item
}

func (e *doctorEngine) checkNetworkRelay(ctx context.Context) DoctorCheckItem {
	item := DoctorCheckItem{
		ID:      doctorCheckNetworkRelay,
		Title:   "网络与中转通道",
		Status:  doctorStatusOK,
		FixRisk: doctorRiskSafe,
		Metrics: map[string]any{},
	}

	cfg, err := loadRelayConfigFromDir(e.stateDir())
	if err != nil {
		item.Status = doctorStatusWarn
		item.Summary = "读取中转配置失败"
		item.Detail = "relay-config unreadable"
		return item
	}
	hasToken := strings.TrimSpace(cfg.RelayToken) != ""
	hasRelayURL := strings.TrimSpace(cfg.RelayURL) != ""
	relayConfigured := cfg.Enabled || hasToken || hasRelayURL
	item.Metrics["relay_configured"] = relayConfigured
	item.Metrics["relay_enabled"] = cfg.Enabled

	if !relayConfigured {
		item.Summary = "仅本机/局域网模式（未启用公网中转）"
		item.Detail = "relay=disabled"
		return item
	}

	// Probe local relay admin status when daemon is running.
	if adminStatus, aerr := queryLocalRelayAdminStatus(ctx, e.stateDir()); aerr == nil && adminStatus != nil {
		connected, _ := adminStatus["connected"].(bool)
		item.Metrics["relay_connected"] = connected
		if connected {
			item.Summary = "中转通道已连接"
			item.Detail = "relay=connected"
		} else {
			item.Status = doctorStatusWarn
			item.Summary = "公网中转当前未连接，可尝试重连"
			item.Detail = "relay=disconnected"
			item.Fixable = true
			item.FixActionID = doctorFixReconnectRelay
			item.FixLabel = "重连中转通道"
			item.FixRisk = doctorRiskSafe
		}
		return item
	}

	item.Summary = "已配置公网中转（守护未暴露管理态或离线）"
	item.Detail = "relay=configured"
	return item
}

func (e *doctorEngine) checkHooksAndGuards(ctx context.Context) DoctorCheckItem {
	_ = ctx
	stDir := e.stateDir()
	item := DoctorCheckItem{
		ID:      doctorCheckHooksAndGuards,
		Title:   "Hook 与安全护栏",
		Status:  doctorStatusOK,
		FixRisk: doctorRiskSafe,
		Metrics: map[string]any{},
	}

	staleVoiceLocks := countStaleVoiceLocks(stDir)
	staleFedLocks := countStaleFedLocks(stDir)
	totalStaleLocks := staleVoiceLocks + staleFedLocks
	hookDrift := detectHookBinaryDrift()
	staleQueued := countStaleQueuedPrompts(e.mgr)

	item.Metrics["stale_voice_locks"] = staleVoiceLocks
	item.Metrics["stale_fed_locks"] = staleFedLocks
	item.Metrics["hook_drift"] = hookDrift
	item.Metrics["stale_queued_prompts"] = staleQueued

	switch {
	case totalStaleLocks > 0:
		item.Status = doctorStatusWarn
		item.Summary = fmt.Sprintf("检测到 %d 个过期或已退出进程残留安全锁", totalStaleLocks)
		item.Detail = fmt.Sprintf("stale_voice=%d stale_fed=%d", staleVoiceLocks, staleFedLocks)
		item.Fixable = true
		item.FixActionID = doctorFixPruneStaleLocks
		item.FixLabel = "清理残留安全锁"
		item.FixRisk = doctorRiskSafe
	case hookDrift:
		item.Status = doctorStatusWarn
		item.Summary = "检测到 CLI Hook 路径漂移或指向旧 .old 文件"
		item.Detail = "hook_binary_drift=true"
		item.Fixable = true
		item.FixActionID = doctorFixReinstallHooks
		item.FixLabel = "重装并刷新 Hook"
		item.FixRisk = doctorRiskSafe
	case staleQueued > 0:
		item.Status = doctorStatusWarn
		item.Summary = fmt.Sprintf("检测到 %d 条超过 30 分钟滞留的待发队列消息", staleQueued)
		item.Detail = fmt.Sprintf("stale_queued=%d", staleQueued)
	default:
		item.Summary = "Hook 完整，无过期残留硬锁"
		item.Detail = "hooks=ok locks=clean"
	}
	return item
}

func (e *doctorEngine) checkVoicePipeline(ctx context.Context) DoctorCheckItem {
	_ = ctx
	item := DoctorCheckItem{
		ID:      doctorCheckVoicePipeline,
		Title:   "语音助手链路",
		Status:  doctorStatusOK,
		Fixable: false,
		FixRisk: doctorRiskSafe,
		Metrics: map[string]any{},
	}

	cfg, err := loadVoiceConfig(VoiceCLIFlags{}, os.Getenv)
	if err != nil {
		item.Status = doctorStatusWarn
		item.Summary = "读取语音配置失败，请运行 iflyterm voice status 排查"
		item.Detail = "voice_config_error"
		return item
	}
	hasLLM := strings.TrimSpace(cfg.APIBase) != "" && strings.TrimSpace(cfg.Model) != ""
	item.Metrics["llm_configured"] = hasLLM
	item.Metrics["provider"] = strings.TrimSpace(cfg.Provider)
	item.Metrics["stt_mode"] = strings.TrimSpace(cfg.STTMode)

	if !hasLLM {
		item.Status = doctorStatusWarn
		item.Summary = "尚未配置语音前厅模型，请通过「语音设置」或 iflyterm voice setup 配置"
		item.Detail = "llm=unconfigured"
		return item
	}
	item.Summary = fmt.Sprintf("语音前厅已就绪（模型 %s）", strings.TrimSpace(cfg.Model))
	item.Detail = fmt.Sprintf("model=%s provider=%s stt=%s", strings.TrimSpace(cfg.Model), strings.TrimSpace(cfg.Provider), strings.TrimSpace(cfg.STTMode))
	return item
}

func (e *doctorEngine) checkTerminalAndCache(ctx context.Context) DoctorCheckItem {
	_ = ctx
	stDir := e.stateDir()
	item := DoctorCheckItem{
		ID:      doctorCheckTerminalAndDisk,
		Title:   "终端会话与缓存",
		Status:  doctorStatusOK,
		FixRisk: doctorRiskSafe,
		Metrics: map[string]any{},
	}

	sessDir := filepath.Join(stDir, "sessions")
	deadSessions, liveSessions := inspectSessionFilesHealth(sessDir)
	stateBytes := dirSizeBounded(stDir, 2000)
	diagBytes := fileSizeOrZero(filepath.Join(stDir, "android-diag.log")) + dirSizeBounded(filepath.Join(stDir, "android-diag-history"), 200)

	item.Metrics["live_sessions"] = liveSessions
	item.Metrics["dead_sessions"] = deadSessions
	item.Metrics["state_dir_bytes"] = stateBytes
	item.Metrics["android_diag_bytes"] = diagBytes

	if deadSessions > 0 {
		item.Status = doctorStatusWarn
		item.Summary = fmt.Sprintf("存在 %d 个已退出或损坏的会话文件可清理", deadSessions)
		item.Detail = fmt.Sprintf("live=%d dead=%d state_kb=%d", liveSessions, deadSessions, stateBytes/1024)
		item.Fixable = true
		item.FixActionID = doctorFixPruneDeadSessions
		item.FixLabel = "清理僵尸会话文件"
		item.FixRisk = doctorRiskSafe
		return item
	}
	item.Summary = fmt.Sprintf("会话状态健康（活跃 %d 个，状态目录 %.1f MB）", liveSessions, float64(stateBytes)/(1024*1024))
	item.Detail = fmt.Sprintf("live=%d dead=0 state_bytes=%d", liveSessions, stateBytes)
	return item
}

// --- Safe Self-Healing Actions ---

func doctorActionRisk(actionID string) (string, bool) {
	switch actionID {
	case doctorFixPruneOldBackups,
		doctorFixReconnectRelay,
		doctorFixReinstallHooks,
		doctorFixPruneStaleLocks,
		doctorFixPruneDeadSessions:
		return doctorRiskSafe, true
	case doctorFixRestartDaemonTask:
		return doctorRiskConfirm, true
	default:
		return "", false
	}
}

func isAllowedDoctorFixInTempWeb(actionID string) bool {
	return actionID == doctorFixPruneStaleLocks || actionID == doctorFixReconnectRelay
}

func (e *doctorEngine) Fix(ctx context.Context, req doctorFixRequest, isTempWeb bool) (DoctorFixResponse, int, string, string) {
	if len(req.ActionIDs) == 0 {
		return DoctorFixResponse{}, http.StatusBadRequest, "invalid_action", "请指定至少一个修复动作"
	}

	seen := make(map[string]bool)
	var expanded []string
	for _, raw := range req.ActionIDs {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if a == doctorFixAllSafe {
			allSafe := []string{
				doctorFixPruneOldBackups,
				doctorFixReconnectRelay,
				doctorFixReinstallHooks,
				doctorFixPruneStaleLocks,
				doctorFixPruneDeadSessions,
			}
			for _, sa := range allSafe {
				if isTempWeb && !isAllowedDoctorFixInTempWeb(sa) {
					continue
				}
				if !seen[sa] {
					seen[sa] = true
					expanded = append(expanded, sa)
				}
			}
			continue
		}
		risk, valid := doctorActionRisk(a)
		if !valid {
			return DoctorFixResponse{}, http.StatusBadRequest, "invalid_action", fmt.Sprintf("不支持的修复动作: %s", a)
		}
		if isTempWeb && !isAllowedDoctorFixInTempWeb(a) {
			return DoctorFixResponse{}, http.StatusForbidden, "forbidden_in_temp_web", fmt.Sprintf("公网临时网页会话禁止执行动作: %s", a)
		}
		if risk == doctorRiskConfirm && !req.ConfirmHighImpact {
			return DoctorFixResponse{}, http.StatusBadRequest, "confirm_required", fmt.Sprintf("高影响修复动作 %s 需要 confirm_high_impact=true", a)
		}
		if !seen[a] {
			seen[a] = true
			expanded = append(expanded, a)
		}
	}
	if len(expanded) == 0 {
		return DoctorFixResponse{}, http.StatusBadRequest, "invalid_action", "无可执行的有效修复动作"
	}

	fixBudget := e.fixTimeout
	if fixBudget <= 0 {
		fixBudget = doctorDefaultFixBudget
	}
	if ctx == nil {
		ctx = context.Background()
	}

	results := make([]DoctorFixResult, 0, len(expanded))
	for _, actionID := range expanded {
		aCtx, aCancel := context.WithTimeout(ctx, fixBudget)
		msg, err := e.runFixAction(aCtx, actionID)
		aCancel()
		if err != nil {
			results = append(results, DoctorFixResult{
				ActionID: actionID,
				OK:       false,
				Message:  err.Error(),
			})
		} else {
			results = append(results, DoctorFixResult{
				ActionID: actionID,
				OK:       true,
				Message:  msg,
			})
		}
	}

	e.InvalidateCache()
	report := e.Run(ctx, true)
	return DoctorFixResponse{
		OK:      true,
		Results: results,
		Report:  report,
	}, http.StatusOK, "", ""
}

func (e *doctorEngine) runFixAction(ctx context.Context, actionID string) (string, error) {
	if fn, ok := e.customFixes[actionID]; ok && fn != nil {
		return fn(ctx)
	}
	switch actionID {
	case doctorFixPruneOldBackups:
		removed, skipped := pruneOldBackupFilesInDir(e.binDir())
		if skipped > 0 {
			return fmt.Sprintf("已清理 %d 个旧 .old/.prev 备份（%d 个占用中已跳过，用户 .bak* 均保留）", removed, skipped), nil
		}
		return fmt.Sprintf("已清理 %d 个旧 .old/.prev 备份（每程序保留最新 1 份，用户 .bak* 均保留）", removed), nil

	case doctorFixReconnectRelay:
		if e.relayReloadFn != nil {
			if err := e.relayReloadFn(ctx); err != nil {
				return "", err
			}
			return "已触发中转通道重载重连", nil
		}
		if err := triggerLocalRelayAdminReload(ctx, e.stateDir()); err != nil {
			return "", err
		}
		return "已触发中转通道重载重连", nil

	case doctorFixReinstallHooks:
		if e.reinstallFn != nil {
			if err := e.reinstallFn(ctx); err != nil {
				return "", err
			}
			return "已重装 agy/claude Hook 并更新路径", nil
		}
		hookArgs := []string{"install"}
		if webInfo, ok := discoverLocalWebInfoFromDir(e.stateDir()); ok && webInfo.Port > 0 && webInfo.Port < 65536 {
			hookArgs = append(hookArgs, "--port", strconv.Itoa(webInfo.Port))
		}
		if code := runHookCLI(hookArgs); code != 0 {
			return "", fmt.Errorf("Hook 安装返回错误码 %d", code)
		}
		return "已重装 agy/claude Hook 并更新路径", nil

	case doctorFixPruneStaleLocks:
		stDir := e.stateDir()
		nVoice := CleanupExpiredVoiceReadOnlyTurns(stDir, e.now())
		nFed := pruneStaleFedTurnLocks(stDir, e.now())
		return fmt.Sprintf("已清理 %d 个过期/死进程残留安全锁（语音 %d，联邦 %d）", nVoice+nFed, nVoice, nFed), nil

	case doctorFixPruneDeadSessions:
		n := pruneDeadSessionFiles(filepath.Join(e.stateDir(), "sessions"))
		return fmt.Sprintf("已清理 %d 个已退出或损坏的僵尸会话文件", n), nil

	case doctorFixRestartDaemonTask:
		return e.executeRestartDaemonTask(ctx)

	default:
		return "", fmt.Errorf("不支持的修复动作: %s", actionID)
	}
}

func (e *doctorEngine) hasActiveLock() bool {
	if e != nil && e.hasActiveLockFn != nil {
		return e.hasActiveLockFn()
	}
	return hasActiveNonExpiredFedTurn() || hasAnyActiveVoiceReadOnlyTurn()
}

func (e *doctorEngine) verifyHumanAuth(r *http.Request) bool {
	if e != nil && e.verifyHumanAuthFn != nil {
		return e.verifyHumanAuthFn(r)
	}
	var uiNonces *fedUINonceManager
	if e != nil && e.mgr != nil {
		uiNonces = e.mgr.getUINonces()
	}
	return isVerifiedHumanBrowserOrMobile(r, uiNonces)
}

func configureStrictWindowsBreakawayCmd(cmd *exec.Cmd) bool {
	if cmd == nil || runtime.GOOS != "windows" {
		return false
	}
	attr := &syscall.SysProcAttr{}
	v := reflect.ValueOf(attr).Elem()
	hideField := v.FieldByName("HideWindow")
	flagsField := v.FieldByName("CreationFlags")
	if !hideField.IsValid() || !hideField.CanSet() || !flagsField.IsValid() || !flagsField.CanSet() {
		return false
	}
	const (
		winCreateBreakawayFromJob = uint64(0x01000000)
		winCreateNewProcessGroup  = uint64(0x00000200)
		winCreateNoWindow         = uint64(0x08000000)
	)
	hideField.SetBool(true)
	flagsField.SetUint(winCreateBreakawayFromJob | winCreateNewProcessGroup | winCreateNoWindow)
	cmd.SysProcAttr = attr
	return true
}

func queryWinScheduledTaskXML(ctx context.Context, taskName string) (string, error) {
	if winSchtasksQueryOutputFn != nil {
		return winSchtasksQueryOutputFn(ctx, taskName)
	}
	schtasksPath := "schtasks.exe"
	if sysRoot := strings.TrimSpace(os.Getenv("SystemRoot")); sysRoot != "" {
		cand := filepath.Join(sysRoot, "System32", "schtasks.exe")
		if _, err := os.Stat(cand); err == nil {
			schtasksPath = cand
		}
	}
	cmd := exec.CommandContext(ctx, schtasksPath, "/Query", "/TN", taskName, "/XML")
	configureHiddenCmd(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return decodePossibleUTF16Text(out), nil
}

func findMatchingWinDaemonScheduledTask(ctx context.Context, targetExe string) string {
	if normalizeWindowsPathForMatch(targetExe) == "" {
		return ""
	}
	for _, taskName := range []string{"wt-mirror-web", "iFlyTerm-Web", "TailTerm-Web"} {
		qCtx, qCancel := context.WithTimeout(ctx, 3*time.Second)
		taskDef, err := queryWinScheduledTaskXML(qCtx, taskName)
		qCancel()
		if err != nil {
			continue
		}
		if scheduledTaskMatchesTargetExe(taskDef, targetExe) {
			return taskName
		}
	}
	return ""
}

// buildWinDetachedTaskRestartCmd builds a safe PowerShell -Command invocation using only
// single-quoted System32 absolute paths and whitelisted task names (zero double quotes, so Go's
// Windows syscall.EscapeArg NEVER breaks cmd.exe /c quoting with \"...\").
func buildWinDetachedTaskRestartCmd(taskName string, sysRoot string) (string, []string, error) {
	switch taskName {
	case "wt-mirror-web", "iFlyTerm-Web", "TailTerm-Web":
	default:
		return "", nil, fmt.Errorf("拒绝重启未列入白名单的计划任务: %s", taskName)
	}
	root := strings.TrimSpace(sysRoot)
	if root == "" {
		return "", nil, errors.New("未设置 SystemRoot 环境变量，无法定位 System32 绝对路径")
	}
	for _, r := range root {
		if r < 0x20 || r == 0x7f || r == '\'' || r == '"' || r == '`' || r == ';' || r == '$' || r == '|' || r == '&' {
			return "", nil, errors.New("SystemRoot 包含非法字符，已拒绝构造计划任务重启命令")
		}
	}
	psExe := root + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	schtasksExe := root + `\System32\schtasks.exe`
	script := fmt.Sprintf(
		"Start-Sleep -Seconds 1; & '%s' /End /TN '%s' *> $null; Start-Sleep -Seconds 1; & '%s' /Run /TN '%s' *> $null",
		schtasksExe, taskName, schtasksExe, taskName,
	)
	args := []string{"-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script}
	return psExe, args, nil
}

func defaultWinSpawnDetachedTaskRestart(taskName string) error {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	psExe, psArgs, err := buildWinDetachedTaskRestartCmd(taskName, sysRoot)
	if err != nil {
		return err
	}
	if fileSizeOrZero(psExe) <= 0 {
		return fmt.Errorf("未找到系统 PowerShell 可执行文件: %s", psExe)
	}
	schtasksExe := filepath.Join(sysRoot, "System32", "schtasks.exe")
	if fileSizeOrZero(schtasksExe) <= 0 {
		return fmt.Errorf("未找到系统 schtasks 可执行文件: %s", schtasksExe)
	}
	// Wait ~1s so HTTP 200 flushes back to client, then end & re-run the scheduled task from
	// a strictly detached breakaway helper process (NEVER synchronously inside web-daemon!).
	cmd := exec.Command(psExe, psArgs...)
	if !configureStrictWindowsBreakawayCmd(cmd) {
		return errors.New("无法配置 Windows CREATE_BREAKAWAY_FROM_JOB 进程属性")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

func (e *doctorEngine) executeRestartDaemonTask(ctx context.Context) (string, error) {
	exe, _ := os.Executable()
	if e.restartSvcFn != nil {
		ok, desc := e.restartSvcFn(exe)
		if !ok {
			return "", errors.New("未检测到已注册的系统计划任务或托管服务，请手动通过系统服务重启")
		}
		return fmt.Sprintf("已通过系统托管服务触发守护重启（%s）", desc), nil
	}
	if runtime.GOOS == "windows" {
		taskName := findMatchingWinDaemonScheduledTask(ctx, exe)
		if taskName == "" {
			return "", errors.New("未检测到指向当前可执行文件的已启用 Windows 计划任务，请手动执行 Start-ScheduledTask -TaskName 'wt-mirror-web'")
		}
		spawnFn := e.winDetachedRestartFn
		if spawnFn == nil {
			spawnFn = defaultWinSpawnDetachedTaskRestart
		}
		if err := spawnFn(taskName); err != nil {
			return "", fmt.Errorf("当前进程受 Windows Job Object 限制，无法脱离启动重启辅助进程 (%v)；已拒绝同步停止以防守护永久离线，请在本机手动执行 Start-ScheduledTask -TaskName '%s'", err, taskName)
		}
		return fmt.Sprintf("已通过脱离辅助进程调度系统计划任务平滑重启（Windows ScheduledTask: %s，约 1s 后生效）", taskName), nil
	}

	// Non-Windows (Linux systemd / macOS launchd): when invoked inside the running web-daemon
	// process itself, delay slightly in a detached goroutine so HTTP 200 completes first.
	if webInfo, ok := discoverLocalWebInfoFromDir(e.stateDir()); ok && webInfo.PID == uint32(os.Getpid()) {
		go func(target string) {
			time.Sleep(800 * time.Millisecond)
			_, _ = webDaemonStartManagedSvcFn(target)
		}(exe)
		return "已调度系统托管服务在约 1s 后平滑重启守护进程", nil
	}
	ok, desc := webDaemonStartManagedSvcFn(exe)
	if !ok {
		return "", errors.New("未检测到已注册的系统计划任务或托管服务，请手动通过系统服务重启")
	}
	return fmt.Sprintf("已通过系统托管服务触发守护重启（%s）", desc), nil
}

// --- Redacted Diagnostic Bundle ---

var (
	doctorPassportRe             = regexp.MustCompile(`\bift1\.[A-Za-z0-9._-]{8,}\b`)
	doctorPrivKeyBlkRe           = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	doctorPrivKeyUnclosedBeginRe = regexp.MustCompile(`(?m)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:\n(?:[A-Za-z0-9+/=]{16,}|[A-Za-z-]+:[^\n]*))*`)
	doctorPrivKeyOrphanEndRe     = regexp.MustCompile(`(?m)(?:(?:^[A-Za-z0-9+/=]{16,}\n)+)?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	doctorURLTokenRe             = regexp.MustCompile(`(?i)([?&](?:token|api_key|apikey|access_token|secret|auth|authorization)=)[^&\s"'#]+`)
	doctorWinUserDirRe           = regexp.MustCompile(`(?i)[A-Z]:(?:\\\\|\\|/)Users(?:\\\\|\\|/)[^\\/\s"'<>|]+(?:(?:\\\\|\\|/))?`)
	doctorMacUserDirRe           = regexp.MustCompile(`/Users/[^/\s"']+/?`)
	doctorLinUserDirRe           = regexp.MustCompile(`/home/[^/\s"']+/?`)
	doctorPrivIP10Re             = regexp.MustCompile(`\b10\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	doctorPrivIP172Re            = regexp.MustCompile(`\b172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}\b`)
	doctorPrivIP192Re            = regexp.MustCompile(`\b192\.168\.\d{1,3}\.\d{1,3}\b`)
	doctorPrivIP100Re            = regexp.MustCompile(`\b100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3}\b`)
)

// redactDoctorText runs the multi-layer redaction pipeline without byte truncation.
func redactDoctorText(raw string, extraSecrets []string) string {
	s := doctorPrivKeyBlkRe.ReplaceAllString(raw, "[REDACTED_PRIVATE_KEY]")
	s = doctorPrivKeyUnclosedBeginRe.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = doctorPrivKeyOrphanEndRe.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = doctorPassportRe.ReplaceAllString(s, "[REDACTED_PASSPORT]")
	s = doctorURLTokenRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = scrubVoiceToolOutput(s)
	s = redactDiagOutput(s)
	for _, sec := range extraSecrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 8 {
			s = strings.ReplaceAll(s, sec, "[REDACTED_LOCAL_TOKEN]")
		}
	}
	s = doctorWinUserDirRe.ReplaceAllString(s, "~/")
	s = doctorMacUserDirRe.ReplaceAllString(s, "~/")
	s = doctorLinUserDirRe.ReplaceAllString(s, "~/")
	s = doctorPrivIP10Re.ReplaceAllString(s, "10.x.x.x")
	s = doctorPrivIP172Re.ReplaceAllString(s, "172.x.x.x")
	s = doctorPrivIP192Re.ReplaceAllString(s, "192.168.x.x")
	s = doctorPrivIP100Re.ReplaceAllString(s, "100.x.x.x")
	return s
}

func redactDoctorReportCopy(rep DoctorReport, secrets []string) DoctorReport {
	cp := rep
	cp.Checks = make([]DoctorCheckItem, len(rep.Checks))
	for i, c := range rep.Checks {
		c.Summary = redactDoctorText(c.Summary, secrets)
		c.Detail = redactDoctorText(c.Detail, secrets)
		if len(c.Metrics) > 0 {
			m := make(map[string]any, len(c.Metrics))
			for k, v := range c.Metrics {
				if sv, ok := v.(string); ok {
					m[k] = redactDoctorText(sv, secrets)
				} else {
					m[k] = v
				}
			}
			c.Metrics = m
		}
		cp.Checks[i] = c
	}
	return cp
}

// redactDoctorBundle applies the full multi-layer redaction pipeline and enforces the 64KB cap.
func redactDoctorBundle(raw string, extraSecrets []string) string {
	s := redactDoctorText(raw, extraSecrets)
	if len(s) <= doctorMaxBundleBytes {
		return s
	}
	const suffix = "\n...[truncated at 64KB limit]"
	return truncateUTF8Bytes(s, doctorMaxBundleBytes-len(suffix)) + suffix
}

func (e *doctorEngine) collectLocalSecretTokens() []string {
	stDir := e.stateDir()
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= 8 {
			out = append(out, v)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "web-token")); err == nil {
		add(string(raw))
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "hook-token")); err == nil {
		add(string(raw))
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "web.json")); err == nil {
		var w struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &w) == nil {
			add(w.Token)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "admin.json")); err == nil {
		var a struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &a) == nil {
			add(a.Token)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "relay-config.json")); err == nil {
		var rc RelayConfig
		if json.Unmarshal(raw, &rc) == nil {
			add(rc.RelayToken)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(stDir, "voice.json")); err == nil {
		var vc voiceFileConfig
		if json.Unmarshal(raw, &vc) == nil {
			add(vc.APIKey)
			add(vc.STTAPIKey)
		}
	}
	return out
}

func (e *doctorEngine) BuildBundle(ctx context.Context, format string) (string, string) {
	report := e.Run(ctx, false)
	stDir := e.stateDir()
	secrets := e.collectLocalSecretTokens()

	// Last 50 lines of web-daemon.log: MUST run full-block multiline redactDoctorText BEFORE
	// splitting by newline so multiline PEM private key blocks are completely scrubbed!
	var recentLogs []string
	if raw, err := readFileTail(filepath.Join(stDir, "web-daemon.log"), 64*1024); err == nil {
		normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
		redactedWhole := redactDoctorText(normalized, secrets)
		lines := strings.Split(redactedWhole, "\n")
		for _, ln := range lines {
			t := strings.TrimSpace(ln)
			if t != "" {
				recentLogs = append(recentLogs, t)
			}
		}
		if len(recentLogs) > 50 {
			recentLogs = recentLogs[len(recentLogs)-50:]
		}
	}

	var perfSummary map[string]any
	if e.voicePerfStore != nil {
		an := e.voicePerfStore.Analyze(voicePerfQueryOpts{Limit: 30})
		stageBrief := make([]map[string]any, 0, len(an.Stages))
		for _, st := range an.Stages {
			if st.Count <= 0 {
				continue
			}
			stageBrief = append(stageBrief, map[string]any{
				"key":    st.Key,
				"count":  st.Count,
				"p50_ms": st.P50Ms,
				"p95_ms": st.P95Ms,
			})
		}
		perfSummary = map[string]any{
			"enabled":       e.voicePerfStore.IsEnabled(),
			"total_matched": an.TotalMatched,
			"error_count":   an.ErrorCount,
			"stages":        stageBrief,
		}
	}

	relayCfg, _ := loadRelayConfigFromDir(stDir)
	switches := map[string]any{
		"relay_configured": relayCfg.Enabled || strings.TrimSpace(relayCfg.RelayToken) != "" || strings.TrimSpace(relayCfg.RelayURL) != "",
		"relay_enabled":    relayCfg.Enabled,
	}

	cleanReport := redactDoctorReportCopy(report, secrets)

	if strings.EqualFold(strings.TrimSpace(format), "json") {
		// Redact ALL structured fields & log lines BEFORE JSON marshaling, and fit strictly
		// inside 64KB by trimming recent_log_lines so the returned JSON is always valid AND 0-leak.
		sanitizedLogs := make([]string, 0, len(recentLogs))
		logBudget := 36 * 1024
		truncated := false
		for _, ln := range recentLogs {
			cleanLn := redactDoctorText(ln, secrets)
			if len(cleanLn) > 1024 {
				cleanLn = truncateUTF8Bytes(cleanLn, 1024) + "...[truncated]"
				truncated = true
			}
			if logBudget-len(cleanLn) < 0 {
				truncated = true
				break
			}
			logBudget -= len(cleanLn)
			sanitizedLogs = append(sanitizedLogs, cleanLn)
		}
		payload := map[string]any{
			"ok":               true,
			"generated_at_ms":  e.now().UnixMilli(),
			"app_version":      cleanReport.AppVersion,
			"os":               cleanReport.OS,
			"arch":             cleanReport.Arch,
			"truncated":        truncated,
			"report":           cleanReport,
			"config_switches":  switches,
			"recent_log_lines": sanitizedLogs,
			"voice_perf":       perfSummary,
		}
		b, _ := json.MarshalIndent(payload, "", "  ")
		for len(b) > doctorMaxBundleBytes && len(sanitizedLogs) > 0 {
			sanitizedLogs = sanitizedLogs[:len(sanitizedLogs)/2]
			payload["recent_log_lines"] = sanitizedLogs
			payload["truncated"] = true
			b, _ = json.MarshalIndent(payload, "", "  ")
		}
		if len(b) > doctorMaxBundleBytes {
			// Final safety net: drop log lines & compact JSON so response remains strictly valid JSON <= 64KB.
			payload["recent_log_lines"] = []string{}
			payload["truncated"] = true
			b, _ = json.Marshal(payload)
		}
		return string(b), "application/json; charset=utf-8"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "=== iFlyTerm Doctor Diagnostic Bundle ===\n")
	fmt.Fprintf(&sb, "version=%s os=%s/%s overall=%s duration=%dms\n\n",
		cleanReport.AppVersion, cleanReport.OS, cleanReport.Arch, cleanReport.OverallStatus, cleanReport.DurationMs)
	sb.WriteString("[Checks]\n")
	for _, c := range cleanReport.Checks {
		fmt.Fprintf(&sb, "- [%s] %s (%s): %s | %s (%dms)\n",
			strings.ToUpper(c.Status), c.ID, c.Title, c.Summary, c.Detail, c.DurationMs)
	}
	sb.WriteString("\n[Config Switches]\n")
	fmt.Fprintf(&sb, "relay_configured=%v relay_enabled=%v\n", switches["relay_configured"], switches["relay_enabled"])
	if perfSummary != nil {
		sb.WriteString("\n[Voice Perf Summary]\n")
		if pb, perr := json.Marshal(perfSummary); perr == nil {
			sb.WriteString(string(pb) + "\n")
		}
	}
	sb.WriteString("\n[Recent Daemon Log Tail (<=50 lines)]\n")
	if len(recentLogs) == 0 {
		sb.WriteString("(none)\n")
	} else {
		sb.WriteString(strings.Join(recentLogs, "\n") + "\n")
	}
	return redactDoctorBundle(sb.String(), secrets), "text/plain; charset=utf-8"
}

// --- HTTP Routes & CLI ---

func registerDoctorRoutes(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	engine *doctorEngine,
) {
	if mux == nil || engine == nil {
		return
	}
	mux.HandleFunc("/api/doctor", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
		report := engine.Run(r.Context(), refresh)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(report)
	})

	mux.HandleFunc("/api/doctor/fix", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, doctorMaxFixBodyBytes)
		var req doctorFixRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "invalid_json", "error": "请求体 JSON 无效或超过 4KB 限制"})
			return
		}
		isTempWeb := false
		if ra, ok := RelayAuthFromContext(r.Context()); ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb) {
			isTempWeb = true
		}
		hasConfirmAction := false
		for _, rawAct := range req.ActionIDs {
			if risk, ok := doctorActionRisk(strings.TrimSpace(rawAct)); ok && risk == doctorRiskConfirm {
				hasConfirmAction = true
				break
			}
		}
		if hasConfirmAction {
			if isTempWeb {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "forbidden_in_temp_web",
					"error": "公网临时网页会话禁止执行高影响守护重启",
				})
				return
			}
			// W3-P0-2: Confirm-level actions (restart_daemon_task) MUST pass strict verified-human
			// authentication (paired mobile mTLS, PID-bound loopback admin token, or ui_ticket
			// browser session cookie) AND must NOT run while an active fed/voice lock is held.
			if !engine.verifyHumanAuth(r) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "forbidden_human_auth_required",
					"error": "高影响守护重启仅允许经验证的人类客户端（配对手机 mTLS / 浏览器管理会话 / 本机管理令牌）触发，禁止普通 Bearer Token 或 Agent 会话代调",
				})
				return
			}
			if engine.hasActiveLock() {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"code":  "forbidden_during_active_lock",
					"error": "当前主机存在活跃跨机协作或语音只读安全锁，禁止在任务执行期间重启守护",
				})
				return
			}
		}
		resp, status, errCode, errMsg := engine.Fix(r.Context(), req, isTempWeb)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if status != http.StatusOK {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": errCode, "error": errMsg})
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/api/doctor/bundle", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		format := strings.TrimSpace(r.URL.Query().Get("format"))
		if format == "" {
			format = "text"
		}
		body, ct := engine.BuildBundle(r.Context(), format)
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, body)
	})
}

func runDoctorCLI(args []string) int {
	doFix := false
	asJSON := false
	bundlePath := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--fix":
			doFix = true
		case "--json":
			asJSON = true
		case "--bundle":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "错误: --bundle 缺少输出文件路径")
				return 2
			}
			bundlePath = strings.TrimSpace(args[i+1])
			i++
		case "-h", "--help", "help":
			fmt.Println("用法: iflyterm doctor [--fix] [--json] [--bundle <路径>]")
			fmt.Println("  --fix             自动执行全部安全修复动作（all_safe）")
			fmt.Println("  --json            以 JSON 格式输出 5 项体检报告")
			fmt.Println("  --bundle <路径>   导出脱敏诊断包（<=64KB，0600 权限）")
			return 0
		default:
			fmt.Fprintf(os.Stderr, "未知参数: %s\n", args[i])
			return 2
		}
	}

	eng := newDoctorEngine(nil)
	ctx := context.Background()
	var report DoctorReport
	if doFix {
		resp, status, _, errMsg := eng.Fix(ctx, doctorFixRequest{ActionIDs: []string{doctorFixAllSafe}}, false)
		if status != http.StatusOK {
			fmt.Fprintf(os.Stderr, "自动修复失败: %s\n", errMsg)
			return 1
		}
		report = resp.Report
		if !asJSON {
			for _, r := range resp.Results {
				mark := "OK"
				if !r.OK {
					mark = "FAIL"
				}
				fmt.Printf("[FIX %s] %s: %s\n", mark, r.ActionID, r.Message)
			}
		}
	} else {
		report = eng.Run(ctx, true)
	}

	if bundlePath != "" {
		fmtKind := "text"
		if strings.HasSuffix(strings.ToLower(bundlePath), ".json") {
			fmtKind = "json"
		}
		content, _ := eng.BuildBundle(ctx, fmtKind)
		if err := atomicWriteFile(bundlePath, []byte(content)); err != nil {
			fmt.Fprintf(os.Stderr, "写入脱敏诊断包失败: %v\n", err)
			return 1
		}
		if !asJSON {
			fmt.Printf("已导出脱敏诊断包 (%d bytes): %s\n", len(content), bundlePath)
		}
	}

	if asJSON {
		b, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("iFlyTerm Doctor (%s, %s/%s) -> %s (%dms)\n",
			report.AppVersion, report.OS, report.Arch, strings.ToUpper(report.OverallStatus), report.DurationMs)
		for _, c := range report.Checks {
			fmt.Printf("  [%s] %-18s %s\n", strings.ToUpper(c.Status), c.ID, c.Summary)
		}
	}
	if report.OverallStatus == doctorStatusError {
		return 1
	}
	return 0
}

// --- Internal Filesystem & Probe Helpers ---

// doctorManagedBinaryBases restricts backup pruning strictly to iFlyTerm's own binaries so
// shared bin directories (/usr/local/bin, ~/.local/bin, C:\tools) can NEVER lose third-party files.
var doctorManagedBinaryBases = []string{
	"wt-mirror.exe",
	"iflyterm.exe",
	"tailterm.exe",
	"wt-mirror",
	"iflyterm",
	"tailterm",
}

func parseBackupBaseName(name string) (base string, isOldOrPrev bool) {
	low := strings.ToLower(strings.TrimSpace(name))
	// Explicitly NEVER match user manual .bak* files!
	if low == "" || strings.Contains(low, ".bak") {
		return "", false
	}
	for _, cand := range doctorManagedBinaryBases {
		if isManagedBackupFileName(low, cand) {
			return cand, true
		}
	}
	return "", false
}

func countStaleBackupFiles(dir string) int {
	if strings.TrimSpace(dir) == "" {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	counts := make(map[string]int)
	for _, de := range entries {
		if !de.Type().IsRegular() {
			continue
		}
		if base, ok := parseBackupBaseName(de.Name()); ok {
			counts[base]++
		}
	}
	stale := 0
	for _, n := range counts {
		if n > 1 {
			stale += n - 1
		}
	}
	return stale
}

// pruneOldBackupFilesInDir removes older managed .old*/.prev* backups while ALWAYS retaining
// the newest 1 backup per managed executable base, NEVER touching user manual .bak* files,
// non-regular symlinks, or unrelated third-party binaries.
func pruneOldBackupFilesInDir(dir string) (removed int, skipped int) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	type backupItem struct {
		name    string
		path    string
		modNano int64
	}
	groups := make(map[string][]backupItem)
	for _, de := range entries {
		if !de.Type().IsRegular() {
			continue
		}
		base, ok := parseBackupBaseName(de.Name())
		if !ok {
			continue
		}
		fi, ierr := de.Info()
		if ierr != nil || !fi.Mode().IsRegular() {
			continue
		}
		groups[base] = append(groups[base], backupItem{
			name:    de.Name(),
			path:    filepath.Join(dir, de.Name()),
			modNano: fi.ModTime().UnixNano(),
		})
	}
	for _, list := range groups {
		if len(list) <= 1 {
			continue
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].modNano != list[j].modNano {
				return list[i].modNano > list[j].modNano
			}
			return list[i].name > list[j].name
		})
		// Keep list[0] (newest 1 backup), prune list[1:].
		for _, old := range list[1:] {
			if err := os.Remove(old.path); err != nil {
				skipped++
			} else {
				removed++
			}
		}
	}
	return removed, skipped
}

func countStaleVoiceLocks(stateDir string) int {
	dir := voiceTurnStateDirFor(stateDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	now := time.Now()
	stale := 0
	for _, de := range entries {
		if de.IsDir() || !strings.HasPrefix(de.Name(), voiceTurnStateFilePrefix) || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		pidStr := strings.TrimSuffix(strings.TrimPrefix(de.Name(), voiceTurnStateFilePrefix), ".json")
		n, perr := strconv.ParseUint(pidStr, 10, 32)
		if perr != nil || n == 0 {
			stale++
			continue
		}
		if st, _ := ReadVoiceReadOnlyTurnInDir(stateDir, uint32(n), now); st == nil {
			stale++
		}
	}
	return stale
}

func countStaleFedLocks(stateDir string) int {
	dir := filepath.Join(stateDir, "fed-turn-state")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	nowMs := time.Now().UnixMilli()
	stale := 0
	for _, de := range entries {
		if de.IsDir() || !strings.HasPrefix(de.Name(), "wt_pid_") || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(dir, de.Name()))
		if rerr != nil {
			stale++
			continue
		}
		var st FedActiveTurnState
		if json.Unmarshal(raw, &st) != nil || st.WTPID == 0 || (st.ExpiresAtMs > 0 && nowMs > st.ExpiresAtMs) || !isProcessAlive(st.WTPID) {
			stale++
		}
	}
	return stale
}

func pruneStaleFedTurnLocks(stateDir string, now time.Time) int {
	dir := filepath.Join(stateDir, "fed-turn-state")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	nowMs := now.UnixMilli()
	removed := 0
	for _, de := range entries {
		if de.IsDir() || !strings.HasPrefix(de.Name(), "wt_pid_") || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, de.Name())
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		var st FedActiveTurnState
		if json.Unmarshal(raw, &st) != nil || st.WTPID == 0 || (st.ExpiresAtMs > 0 && nowMs > st.ExpiresAtMs) || !isProcessAlive(st.WTPID) {
			if os.Remove(p) == nil {
				removed++
			}
		}
	}
	return removed
}

func detectHookBinaryDrift() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	paths := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "hooks.json"),
		filepath.Join(home, ".gemini", "config", "hooks.json"),
		filepath.Join(home, ".claude", "settings.json"),
	}
	for _, p := range paths {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		low := strings.ToLower(string(raw))
		if strings.Contains(low, ".old.") || strings.Contains(low, ".prev.") {
			return true
		}
	}
	return false
}

func countStaleQueuedPrompts(mgr *agyManager) int {
	if mgr == nil || mgr.queues == nil {
		return 0
	}
	cutoff := time.Now().Add(-30 * time.Minute).UnixMilli()
	mgr.queues.mu.Lock()
	defer mgr.queues.mu.Unlock()
	stale := 0
	for _, list := range mgr.queues.queues {
		for _, it := range list {
			if it.CreatedAt > 0 && it.CreatedAt < cutoff {
				stale++
			}
		}
	}
	return stale
}

func inspectSessionFilesHealth(sessDir string) (dead int, live int) {
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return 0, 0
	}
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(de.Name()), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(sessDir, de.Name()))
		if rerr != nil {
			dead++
			continue
		}
		var sf SessionFile
		if json.Unmarshal(raw, &sf) != nil || sf.PID == 0 || !isProcessAlive(sf.PID) {
			dead++
		} else {
			live++
		}
	}
	return dead, live
}

func pruneDeadSessionFiles(sessDir string) int {
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(de.Name()), ".json") {
			continue
		}
		p := filepath.Join(sessDir, de.Name())
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		var sf SessionFile
		if json.Unmarshal(raw, &sf) != nil || sf.PID == 0 || !isProcessAlive(sf.PID) {
			if os.Remove(p) == nil {
				removed++
			}
		}
	}
	return removed
}

func dirSizeBounded(root string, maxFiles int) int64 {
	var total int64
	seen := 0
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		seen++
		if seen > maxFiles {
			return filepath.SkipAll
		}
		if fi, ierr := d.Info(); ierr == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func fileSizeOrZero(p string) int64 {
	if fi, err := os.Stat(p); err == nil {
		return fi.Size()
	}
	return 0
}

// doctorLocalHTTPClient builds a loopback-only HTTP client that disables environment proxies
// (preventing HTTP_PROXY token exfiltration) and refuses 30x redirects.
func doctorLocalHTTPClient(timeout time.Duration) (*http.Client, func()) {
	tr := &http.Transport{
		Proxy: nil,
	}
	hc := &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return hc, tr.CloseIdleConnections
}

// isDoctorLoopbackAddr verifies that host:port targets strictly a loopback IP (127.0.0.0/8, ::1)
// or literal "localhost" so a tampered admin.json cannot exfiltrate Bearer tokens off-host.
func isDoctorLoopbackAddr(addr string) bool {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || strings.TrimSpace(port) == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func loadRelayConfigFromDir(stateDir string) (RelayConfig, error) {
	var cfg RelayConfig
	raw, err := os.ReadFile(filepath.Join(stateDir, "relay-config.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return RelayConfig{}, err
	}
	return cfg, nil
}

func queryLocalRelayAdminStatus(ctx context.Context, stateDir string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, "admin.json"))
	if err != nil {
		return nil, err
	}
	var info adminInfoFile
	if err := json.Unmarshal(raw, &info); err != nil || info.Addr == "" || info.Token == "" {
		return nil, errors.New("invalid admin.json")
	}
	if !isDoctorLoopbackAddr(info.Addr) {
		return nil, errors.New("admin.json addr is not loopback")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+info.Addr+"/admin/relay/status", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	hc, closeHC := doctorLocalHTTPClient(800 * time.Millisecond)
	defer closeHC()
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("admin status HTTP %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func triggerLocalRelayAdminReload(ctx context.Context, stateDir string) error {
	raw, err := os.ReadFile(filepath.Join(stateDir, "admin.json"))
	if err != nil {
		return errors.New("未找到运行中的本地中转管理面 (admin.json)")
	}
	var info adminInfoFile
	if err := json.Unmarshal(raw, &info); err != nil || info.Addr == "" || info.Token == "" {
		return errors.New("admin.json 格式无效")
	}
	if !isDoctorLoopbackAddr(info.Addr) {
		return errors.New("admin.json 监听地址非本机回环地址，已拒绝发送管理凭证")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+info.Addr+"/admin/relay/reload", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	hc, closeHC := doctorLocalHTTPClient(4 * time.Second)
	defer closeHC()
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("中转重载返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
