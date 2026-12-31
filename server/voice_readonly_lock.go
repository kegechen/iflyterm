package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	voiceTurnStateDirName    = "voice-turn-state"
	voiceTurnStateFilePrefix = "wt_pid_"
	voiceReadOnlyTurnTTL     = 120 * time.Second
	voiceTurnWatchdogPeriod  = 30 * time.Second
)

// VoiceReadOnlyTurnState represents an active Fail-Closed PreToolUse hard read-only lock
// for a single voice read-only dispatch turn on a host terminal tab (and its entire Subagent tree).
type VoiceReadOnlyTurnState struct {
	WTPID            uint32   `json:"wt_pid"`
	SessionStartedAt int64    `json:"session_started_at,omitempty"`
	ConversationID   string   `json:"conversation_id,omitempty"`
	AllowedRoots     []string `json:"allowed_roots"`
	StartedAtMs      int64    `json:"started_at_ms"`
	ExpiresAtMs      int64    `json:"expires_at_ms"`
}

var (
	voiceTurnStateMu          sync.Mutex
	readActiveFedTurnForVoice = ReadActiveFedTurn
	isVoiceLockProcessAliveFn = isProcessAlive

	errVoiceReadOnlyFedTurnConflict = errors.New("voice-readonly-turn: active cross-host fed-turn conflict")
)

func voiceTurnStateDirFor(stateDir string) string {
	return filepath.Join(stateDir, voiceTurnStateDirName)
}

func voiceTurnStateFilePathFor(stateDir string, wtPID uint32) string {
	return filepath.Join(voiceTurnStateDirFor(stateDir), fmt.Sprintf("%s%d.json", voiceTurnStateFilePrefix, wtPID))
}

func cleanVoiceAllowedRoots(roots []string) []string {
	var out []string
	seen := make(map[string]bool, len(roots))
	for _, r := range roots {
		c := canonicalizePathBestEffort(strings.TrimSpace(r))
		if c == "" {
			continue
		}
		k := normalizeSlashCleanLower(c)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}

// WriteVoiceReadOnlyTurn atomically persists <stateDir>/voice-turn-state/wt_pid_<N>.json (0600).
// Fails closed if wt_pid == 0 or allowed_roots is empty.
func WriteVoiceReadOnlyTurn(st VoiceReadOnlyTurnState) error {
	return WriteVoiceReadOnlyTurnInDir(stateRootDir(), st)
}

// WriteVoiceReadOnlyTurnIfNoFedTurn atomically verifies inside the OS store lock that no active
// fed-turn-state exists for st.WTPID before writing voice-turn-state, closing the TOCTOU window (P1-2).
func WriteVoiceReadOnlyTurnIfNoFedTurn(st VoiceReadOnlyTurnState) error {
	return WriteVoiceReadOnlyTurnIfNoFedTurnInDir(stateRootDir(), st)
}

func WriteVoiceReadOnlyTurnIfNoFedTurnInDir(stateDir string, st VoiceReadOnlyTurnState) error {
	return writeVoiceReadOnlyTurnInternal(stateDir, st, true)
}

func WriteVoiceReadOnlyTurnInDir(stateDir string, st VoiceReadOnlyTurnState) error {
	return writeVoiceReadOnlyTurnInternal(stateDir, st, false)
}

func writeVoiceReadOnlyTurnInternal(stateDir string, st VoiceReadOnlyTurnState, rejectIfFedTurn bool) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("voice-readonly-turn: state dir is empty")
	}
	if st.WTPID == 0 {
		return errors.New("voice-readonly-turn: wt_pid must be > 0")
	}
	st.AllowedRoots = cleanVoiceAllowedRoots(st.AllowedRoots)
	if len(st.AllowedRoots) == 0 {
		return errors.New("voice-readonly-turn: allowed_roots must be non-empty")
	}
	nowMs := time.Now().UnixMilli()
	if st.StartedAtMs <= 0 {
		st.StartedAtMs = nowMs
	}
	if st.SessionStartedAt <= 0 {
		if liveStart := lookupLiveSessionStart(st.WTPID); !liveStart.IsZero() {
			st.SessionStartedAt = liveStart.UnixMilli()
		}
	}
	if st.ExpiresAtMs <= 0 {
		st.ExpiresAtMs = st.StartedAtMs + voiceReadOnlyTurnTTL.Milliseconds()
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	voiceTurnStateMu.Lock()
	defer voiceTurnStateMu.Unlock()
	return withRelayStoreLock(func() error {
		if rejectIfFedTurn {
			fedSt, exists, ferr := readActiveFedTurnFromDir(stateDir, st.WTPID)
			if exists {
				if ferr != nil || fedSt == nil || fedSt.ExpiresAtMs <= 0 || nowMs <= fedSt.ExpiresAtMs {
					return errVoiceReadOnlyFedTurnConflict
				}
			}
		}
		dir := voiceTurnStateDirFor(stateDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		return atomicWriteFile(voiceTurnStateFilePathFor(stateDir, st.WTPID), append(raw, '\n'))
	})
}

// ReadVoiceReadOnlyTurnFromDir reads wt_pid_<N>.json directly (used by PreToolUse hook CLI).
// Returns (state, exists, err). When exists==true && err!=nil, callers MUST Fail-Closed deny.
func ReadVoiceReadOnlyTurnFromDir(stateDir string, wtPID uint32) (*VoiceReadOnlyTurnState, bool, error) {
	if strings.TrimSpace(stateDir) == "" || wtPID == 0 {
		return nil, false, nil
	}
	p := voiceTurnStateFilePathFor(stateDir, wtPID)
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	var st VoiceReadOnlyTurnState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, true, err
	}
	return &st, true, nil
}

// ReadVoiceReadOnlyTurn loads an active (unexpired) voice read-only lock for wtPID from stateRootDir().
func ReadVoiceReadOnlyTurn(wtPID uint32) (*VoiceReadOnlyTurnState, error) {
	return ReadVoiceReadOnlyTurnInDir(stateRootDir(), wtPID, time.Now())
}

func ReadVoiceReadOnlyTurnInDir(stateDir string, wtPID uint32, now time.Time) (*VoiceReadOnlyTurnState, error) {
	if strings.TrimSpace(stateDir) == "" || wtPID == 0 {
		return nil, nil
	}
	voiceTurnStateMu.Lock()
	defer voiceTurnStateMu.Unlock()
	var st *VoiceReadOnlyTurnState
	err := withRelayStoreLock(func() error {
		loaded, exists, rerr := ReadVoiceReadOnlyTurnFromDir(stateDir, wtPID)
		if !exists {
			return nil
		}
		if rerr != nil {
			return rerr
		}
		if loaded != nil && loaded.ExpiresAtMs > 0 && now.UnixMilli() > loaded.ExpiresAtMs {
			return nil
		}
		st = loaded
		return nil
	})
	return st, err
}

// ClearVoiceReadOnlyTurn removes <stateDir>/voice-turn-state/wt_pid_<N>.json under lock.
func ClearVoiceReadOnlyTurn(wtPID uint32) error {
	return ClearVoiceReadOnlyTurnInDir(stateRootDir(), wtPID)
}

func ClearVoiceReadOnlyTurnInDir(stateDir string, wtPID uint32) error {
	if strings.TrimSpace(stateDir) == "" || wtPID == 0 {
		return nil
	}
	voiceTurnStateMu.Lock()
	defer voiceTurnStateMu.Unlock()
	return withRelayStoreLock(func() error {
		err := os.Remove(voiceTurnStateFilePathFor(stateDir, wtPID))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})
}

// CleanupExpiredVoiceReadOnlyTurns sweeps expired lock files from <stateDir>/voice-turn-state/.
func CleanupExpiredVoiceReadOnlyTurns(stateDir string, now time.Time) int {
	if strings.TrimSpace(stateDir) == "" {
		return 0
	}
	dir := voiceTurnStateDirFor(stateDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	nowMs := now.UnixMilli()
	removed := 0
	voiceTurnStateMu.Lock()
	defer voiceTurnStateMu.Unlock()
	_ = withRelayStoreLock(func() error {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasPrefix(name, voiceTurnStateFilePrefix) || !strings.HasSuffix(name, ".json") {
				continue
			}
			full := filepath.Join(dir, name)
			raw, rerr := os.ReadFile(full)
			if rerr != nil {
				continue
			}
			var st VoiceReadOnlyTurnState
			if json.Unmarshal(raw, &st) != nil {
				// Leave brand-new unparseable files alone for 5s, remove old corrupt remnants.
				if info, serr := ent.Info(); serr == nil && now.Sub(info.ModTime()) > 5*time.Second {
					if os.Remove(full) == nil {
						removed++
					}
				}
				continue
			}
			expired := st.ExpiresAtMs > 0 && nowMs > st.ExpiresAtMs
			deadProc := st.WTPID > 0 && isVoiceLockProcessAliveFn != nil && !isVoiceLockProcessAliveFn(st.WTPID)
			if expired || deadProc {
				if os.Remove(full) == nil {
					removed++
				}
			}
		}
		return nil
	})
	return removed
}

// StartVoiceReadOnlyTurnWatchdog periodically sweeps expired voice-turn-state lock files.
func StartVoiceReadOnlyTurnWatchdog(ctx context.Context) {
	if ctx == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(voiceTurnWatchdogPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				CleanupExpiredVoiceReadOnlyTurns(stateRootDir(), time.Now())
			}
		}
	}()
}

// isActiveFedTurnPresent returns true when wtPID has an active (unexpired) cross-host fed-turn-state
// or when reading fed-turn-state fails (Fail-Closed so voice read-only lock never collides with fed-turn).
func isActiveFedTurnPresent(wtPID uint32) bool {
	if wtPID == 0 {
		return false
	}
	st, err := readActiveFedTurnForVoice(wtPID)
	if err != nil {
		return true // Fail-Closed
	}
	if st == nil {
		return false
	}
	if st.ExpiresAtMs > 0 && time.Now().UnixMilli() > st.ExpiresAtMs {
		return false
	}
	return true
}

// canUseVoiceHardReadOnlyLock returns true ONLY when:
// 1. target provider is "agy" or "claude" (supports PreToolUse hard hook),
// 2. verifyHardHookInstalledFn(provider) == nil, and
// 3. target has a non-empty canonical working directory to form an AllowedRoots fence.
func canUseVoiceHardReadOnlyLock(provider, canonCwd string) bool {
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov != providerAgy && prov != providerClaude {
		return false
	}
	if strings.TrimSpace(canonCwd) == "" {
		return false
	}
	return verifyHardHookInstalledFn(prov) == nil
}

// isSafeReadOnlyVoiceDispatchForTarget implements the v2.1 §3.3 dual-track safety verifier:
//   - Track A (hardLockEligible == true, provider ∈ {agy, claude} with verified PreToolUse hard hook
//     and voice-readonly-turn lock): relaxes high-false-positive isolated single-char verbs
//     ("改"/"跑"/"推"/"拉"/"停"/"写") and benign spoken connectors ("顺便看下"/"然后看下"), while
//     strictly retaining explicit compound write phrases ("顺便改"/"然后推"/"然后提交"), write regexes
//     (reReadOnlyGitWriteCmd, reReadOnlyEnWriteVerb, reReadOnlyCnDisposal), secret/shell checks, and
//     the positive read-only verb+target allowlist.
//   - Track B (hardLockEligible == false — codex/pi/astudio or no hard hook installed): 100% preserves
//     the full conservative isSafeReadOnlyVoiceDispatch ruleset unchanged.
func isSafeReadOnlyVoiceDispatchForTarget(prompt, summary, provider string, hardLockEligible bool) (bool, string) {
	if !hardLockEligible {
		return isSafeReadOnlyVoiceDispatch(prompt, summary)
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov != providerAgy && prov != providerClaude {
		return isSafeReadOnlyVoiceDispatch(prompt, summary)
	}
	return isSafeReadOnlyVoiceDispatchHardLocked(prompt, summary)
}

func isSafeReadOnlyVoiceDispatchHardLocked(prompt, summary string) (bool, string) {
	p := strings.TrimSpace(prompt)
	s := strings.TrimSpace(summary)
	if p == "" {
		return false, "指令为空"
	}
	if strings.ContainsAny(p, "\n\r\u2028\u2029\u0085") || strings.ContainsAny(s, "\n\r\u2028\u2029\u0085") {
		return false, "多行指令按保守策略需先确认"
	}
	if utf8.RuneCountInString(p) > 240 {
		return false, "指令较长或较复杂，需先确认后再派发"
	}
	if containsForbiddenVoiceResetCommand(p) {
		return false, "包含受限重置命令"
	}
	pLower := strings.ToLower(p)
	sLower := strings.ToLower(s)
	combinedLower := pLower + " " + sLower

	// Always retain shell operators, URLs, sensitive files/credentials, and exfiltration denylist (P2-2 aligned).
	injectionAndSecretTokens := []string{
		"&&", "||", ";", "；", "|", "｜", "&", "＆", "`", "$(", ">", "<",
		"http://", "https://", "file://", "ssh://",
		".env", ".ssh", "id_rsa", "id_ed25519", "web.json", "voice.json",
		"web-token", "hook-token", "admin.json", "fed-", "devops_api.json", "feishu_config.json",
		".npmrc", ".netrc",
		"relay-config.json", "authorized_devices.json",
		".pem", ".key", ".p12", ".pfx", ".jks", ".keystore",
		"private key", "密钥", "密码", "私钥", "凭证", "凭据", "通行证",
		"环境变量", "外发", "发送出去", "发到", "上传",
	}
	for _, tok := range injectionAndSecretTokens {
		if strings.Contains(combinedLower, tok) {
			return false, "包含命令拼接、外链或敏感凭据特征（" + tok + "），需先确认"
		}
	}

	// Track A retains EXPLICIT compound write phrases & rhetorical write triggers,
	// while removing bare benign spoken connectors ("顺便"/"顺手"/"然后") so phrases like
	// "顺便看下日志" / "然后看下状态" pass under the PreToolUse hard lock.
	explicitCompoundWriteConnectors := []string{
		"顺便改", "顺便修", "顺便提交", "顺便部署", "顺便删", "顺便推", "顺便写", "顺便合并", "顺便重启", "顺便跑",
		"顺手改", "顺手修", "顺手提交", "顺手部署", "顺手删", "顺手推", "顺手写", "顺手合并",
		"然后改", "然后修", "然后提交", "然后部署", "然后删", "然后推", "然后写", "然后合并", "然后重启", "然后跑",
		"并且改", "并且修", "并且提交", "并且部署", "并且删", "并且推", "并且写", "并且合并",
		"同时把", "完之后改", "完成后改", "完之后提", "完成后提",
		"要不", "不得不", "并非不", "不是不", "干脆", "不妨",
		"不能不", "怎能不", "难道不", "何不", "为什么不", "为啥不", "为何不", "不要不", "别不", "不如",
	}
	for _, conn := range explicitCompoundWriteConnectors {
		if strings.Contains(combinedLower, conn) {
			return false, "包含明确复合写操作或变更提议词（" + conn + "），需先确认"
		}
	}

	sanitizedForWriteCheck := reReadOnlySafeNegatedDisclaimer.ReplaceAllString(combinedLower, " ")

	// Retain all explicit write command regexes.
	if m := reReadOnlyGitWriteCmd.FindString(sanitizedForWriteCheck); m != "" {
		return false, "指令涉及 Git 写操作命令（" + strings.TrimSpace(m) + "），需先确认"
	}
	if m := reReadOnlyEnWriteVerb.FindString(sanitizedForWriteCheck); m != "" {
		return false, "指令涉及潜在写操作（" + strings.TrimSpace(m) + "），需先确认"
	}
	if m := reReadOnlyCnDisposal.FindString(pLower); m != "" {
		return false, "指令包含处置式写操作（" + truncateRunes(strings.TrimSpace(m), 24) + "），需先确认"
	}
	if m := reReadOnlyCnDisposal.FindString(sLower); m != "" {
		return false, "摘要包含处置式写操作（" + truncateRunes(strings.TrimSpace(m), 24) + "），需先确认"
	}

	sanitizedForWriteCheck = strings.NewReplacer(
		"无副作用", " ",
		"仅执行只读", " ",
		"只执行只读", " ",
		"只做只读", " ",
		"只读不写", " ",
		"只读查询", " ",
		"只读分析", " ",
	).Replace(sanitizedForWriteCheck)
	sanitizedForWriteCheck = reReadOnlyEnNoun.ReplaceAllString(sanitizedForWriteCheck, " ")
	sanitizedForWriteCheck = reReadOnlyStatusNoun.ReplaceAllString(sanitizedForWriteCheck, " ")
	sanitizedForWriteCheck = reReadOnlyFactQuestion.ReplaceAllString(sanitizedForWriteCheck, " ")
	sanitizedForWriteCheck = reReadOnlyQualCommitChange.ReplaceAllString(sanitizedForWriteCheck, " ")
	sanitizedForWriteCheck = reReadOnlyCommitHeadNoun.ReplaceAllString(sanitizedForWriteCheck, " ")
	sanitizedForWriteCheck = reReadOnlyChangeHeadNoun.ReplaceAllString(sanitizedForWriteCheck, " ")

	if m := reReadOnlyEnDeny.FindString(sanitizedForWriteCheck); m != "" {
		return false, "指令涉及潜在写操作或敏感动作（" + strings.TrimSpace(m) + "），需先确认"
	}

	// Retain explicit multi-character Chinese write/mutation phrases (NO isolated single-char shortCnWriteVerbs).
	cnWritePhrases := []string{
		"修改", "改一下", "改一改", "改动一下", "改掉", "更改", "编辑", "写入", "写代码", "写一个", "改成", "替换",
		"新增", "添加", "加上", "创建", "新建", "删除", "删掉", "移除", "清理", "清空", "清除", "擦除",
		"重置", "回滚", "回退", "还原", "撤销", "重命名", "覆盖", "关闭", "关掉", "关了", "评论",
		"审过", "批准", "拒绝", "打回", "切分支", "切换分支", "拉取", "重跑",
		"提交代码", "提交一下", "提交上去", "推送", "合并", "发布", "部署", "打包", "构建", "编译", "安装", "卸载",
		"升级", "重启", "启动", "停止", "杀掉", "修复", "修一下", "重构", "优化代码", "实现", "补齐",
		"格式化", "签入", "合入", "发版", "提pr", "提 pr", "提个pr", "提个 pr", "发个pr", "发个 pr",
		"创建pr", "创建 pr", "合并pr", "合并 pr",
		"更新", "调整", "发送", "保存", "同步", "应用到", "启用", "禁用", "换成", "干掉", "抹掉",
	}
	for _, kw := range cnWritePhrases {
		if strings.Contains(sanitizedForWriteCheck, kw) {
			return false, "指令涉及明确写操作或副作用（" + kw + "），需先确认"
		}
	}

	// Positive allowlist strictly checks PROMPT ONLY.
	cnReadVerbs := []string{
		"查看", "看下", "看一下", "看看", "帮我看", "查一下", "查下", "查询", "列出", "列一下", "列出来",
		"检查", "统计", "汇总", "分析", "汇报", "报告", "说明", "解释", "排查", "定位", "核查", "核对",
		"读取", "读一下", "检索", "搜索", "对比", "总结", "了解", "问一下",
		"有没有", "有哪些", "有无", "是否还有", "给我看",
	}
	cnReadTargets := []string{
		"提交记录", "提交历史", "提交日志", "提交说明", "提交信息", "最近提交", "最新提交", "最近几次提交",
		"工作区", "改动", "变更", "差异", "仓库", "分支", "状态", "日志", "进度",
		"待评审", "待审查", "评审列表", "评审状态", "pr", "mr",
		"埋点", "耗时", "性能", "延迟", "指标", "数据", "统计", "报告", "结果", "瓶颈", "链路",
		"代码", "文件", "目录", "配置", "报错", "错误", "异常", "问题", "原因", "实现", "逻辑",
		"接口", "会话", "队列", "任务", "历史", "版本", "文档", "计划", "需求", "清单", "摘要", "详情",
		"音色", "模型", "p90", "p95", "jsonl", "trace", "飞书", "单据", "需求池",
	}
	hasVerb := reReadOnlyEnVerb.MatchString(pLower)
	if !hasVerb {
		for _, v := range cnReadVerbs {
			if strings.Contains(pLower, v) {
				hasVerb = true
				break
			}
		}
	}
	hasTarget := reReadOnlyEnTgt.MatchString(pLower) ||
		reReadOnlyCommitHeadNoun.MatchString(pLower) ||
		reReadOnlyQualCommitChange.MatchString(pLower) ||
		reReadOnlyChangeHeadNoun.MatchString(pLower) ||
		reReadOnlyFactQuestion.MatchString(pLower) ||
		reReadOnlyStatusNoun.MatchString(pLower) ||
		reReadOnlyEnNoun.MatchString(pLower)
	if !hasTarget {
		for _, t := range cnReadTargets {
			if strings.Contains(pLower, t) {
				hasTarget = true
				break
			}
		}
	}
	if hasVerb && hasTarget {
		return true, ""
	}
	return false, "未在指令正文同时命中明确的只读查询动词与对象，需先确认"
}

// executeHardLockedReadOnlyDispatch dispatches a Track-A read-only voice query with a strict
// voice-readonly-turn PreToolUse hard lock, obeying the zero-mis-kill invariant:
//   - Direct send + atomic lock write ONLY when the target tab is completely idle
//     (main_run_state=="idle" && running_subagents==0 && running_bg_tasks==0 &&
//      !has_pending_auth && no active fed-turn && no pending queue).
//   - If busy/subagent/bg-task/fed-turn is active: NEVER write the lock ahead of time;
//     enqueue ServerQueuedPrompt{ReadOnlyLock: true, AllowedRoots: [canonCwd]} so DrainOnce
//     re-checks the exact same full-idle invariant and atomically writes the lock right before send.
//   - Any definite pre-write send error immediately rolls back and deletes the lock file.
func (vc *voiceConciergeManager) executeHardLockedReadOnlyDispatch(
	ctx context.Context,
	tab AgyTabSummary,
	d voicePendingDispatch,
	liveState string,
	canonCwd string,
) (string, error) {
	hasAuth := vc.hasPendingAuthReadOnly(tab.WTPID, tab.HasPendingAuth)
	pendingQ := vc.pendingQueueCountReadOnly(tab.ConversationID, tab.WTPID, tab.PendingQueueCount)
	fullyIdle := effectiveMainRunState(tab) == stateIdle &&
		tab.RunningSubagents == 0 &&
		tab.RunningTasks == 0 &&
		!hasAuth &&
		pendingQ == 0 &&
		!isActiveFedTurnPresent(tab.WTPID) &&
		!shouldQueueVoiceDispatch(vc.mgr, tab.WTPID, liveState, tab.StateReason, true)

	if !fullyIdle {
		// NEVER write voice-turn-state while main/subagent/bg-task/fed-turn/queue is active!
		if vc.mgr != nil && vc.mgr.queues != nil {
			if _, _, err := vc.mgr.queues.EnqueueWithOptions(
				d.TargetConvID,
				d.TargetWTPID,
				d.Prompt,
				"voice:"+d.DispatchID,
				true,
				[]string{canonCwd},
			); err != nil {
				return "", err
			}
			vc.invalidateFocusSnapshot(d.TargetWTPID)
			vc.mgr.notify()
			return "queued", nil
		}
		if vc.dispatchFn != nil {
			mode, err := vc.dispatchFn(ctx, d.TargetConvID, d.TargetWTPID, d.Prompt, true, liveState)
			if err == nil {
				vc.invalidateFocusSnapshot(d.TargetWTPID)
			}
			return mode, err
		}
		return "", errors.New("agy queue unavailable for busy hard-locked read-only dispatch")
	}

	if err := WriteVoiceReadOnlyTurnIfNoFedTurn(VoiceReadOnlyTurnState{
		WTPID:          d.TargetWTPID,
		ConversationID: d.TargetConvID,
		AllowedRoots:   []string{canonCwd},
	}); err != nil {
		if errors.Is(err, errVoiceReadOnlyFedTurnConflict) && vc.mgr != nil && vc.mgr.queues != nil {
			// A cross-host fed-turn raced in right before lock acquisition: safely defer to queue!
			if _, _, qerr := vc.mgr.queues.EnqueueWithOptions(
				d.TargetConvID,
				d.TargetWTPID,
				d.Prompt,
				"voice:"+d.DispatchID,
				true,
				[]string{canonCwd},
			); qerr == nil {
				vc.invalidateFocusSnapshot(d.TargetWTPID)
				vc.mgr.notify()
				return "queued", nil
			}
		}
		return "", err
	}

	if vc.dispatchFn != nil {
		mode, err := vc.dispatchFn(ctx, d.TargetConvID, d.TargetWTPID, d.Prompt, false, liveState)
		if err != nil {
			if !errors.Is(err, ErrBrokerAckTimeout) {
				_ = ClearVoiceReadOnlyTurn(d.TargetWTPID)
			}
			return "", err
		}
		if mode == "queued" {
			_ = ClearVoiceReadOnlyTurn(d.TargetWTPID)
		}
		vc.invalidateFocusSnapshot(d.TargetWTPID)
		return mode, nil
	}
	if vc.mgr == nil {
		_ = ClearVoiceReadOnlyTurn(d.TargetWTPID)
		return "", errors.New("agy manager unavailable")
	}
	res, err := vc.mgr.dispatchDirectPrompt(ctx, d.TargetConvID, d.TargetWTPID, d.Prompt, "", "", nil, nil)
	if err != nil {
		if !errors.Is(err, ErrBrokerAckTimeout) {
			_ = ClearVoiceReadOnlyTurn(d.TargetWTPID)
		}
		return "", err
	}
	if !res.Delivered {
		_ = ClearVoiceReadOnlyTurn(d.TargetWTPID)
		return "", fmt.Errorf("dispatch dropped: %s", res.DropReason)
	}
	vc.invalidateFocusSnapshot(d.TargetWTPID)
	return "direct", nil
}
