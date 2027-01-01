package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	roundtableModeReview     = "review"
	roundtableModeBrainstorm = "brainstorm"

	roundtableStatusRunning    = "RUNNING"
	roundtableStatusConverging = "CONVERGING"
	roundtableStatusDone       = "DONE"
	roundtableStatusStopped    = "STOPPED"
	roundtableStatusTimedOut   = "TIMED_OUT"

	roundtableSeatPending  = "pending"
	roundtableSeatThinking = "thinking"
	roundtableSeatReplied  = "replied"
	roundtableSeatTimedOut = "timed_out"
	roundtableSeatStopped  = "stopped"

	roundtableDefaultMaxRounds   = 2
	roundtableHardMaxRounds      = 3
	roundtableMinSeats           = 2
	roundtableMaxSeats           = 5
	roundtableTempWebMaxSeats    = 2
	roundtableTempWebMaxRounds   = 1
	roundtableDefaultTimeoutSec  = 180
	roundtableMinTimeoutSec      = 60
	roundtableMaxTimeoutSec      = 300
	roundtableTotalTTL           = 15 * time.Minute
	roundtableMaxPersisted       = 50
	roundtableMaxMsgBytes        = 4 * 1024
	roundtableMaxNextCtxBytes    = 6 * 1024
	roundtableConvergeLLMTimeout = 12 * time.Second
)

// RoundtableSeat represents a participating Agent seat in a controlled multi-model roundtable.
type RoundtableSeat struct {
	SeatID         string `json:"seat_id"`
	WTPID          uint32 `json:"wt_pid"`
	ConversationID string `json:"conversation_id"`
	ShortCode      string `json:"short_code"`
	Alias          string `json:"alias"`
	RoleBadge      string `json:"role_badge"`
	ColorSlot      string `json:"color_slot"`
	Provider       string `json:"provider"`
	HostHandle     string `json:"host_handle"`
	State          string `json:"state"` // "pending" | "thinking" | "replied" | "timed_out" | "stopped"
	LastReqID      string `json:"last_req_id"`
	ReplyCount     int    `json:"reply_count"`
	BaselineItems  int    `json:"-"` // internal transcript item count when current round dispatched
}

// RoundtableMessage stores one redacted message in the roundtable timeline.
type RoundtableMessage struct {
	MsgID       string `json:"msg_id"`
	Round       int    `json:"round"`
	SeatID      string `json:"seat_id"`
	Alias       string `json:"alias"`
	RoleBadge   string `json:"role_badge"`
	ColorSlot   string `json:"color_slot"`
	Kind        string `json:"kind"` // "topic" | "opinion" | "rebuttal" | "summary" | "system"
	Content     string `json:"content"`
	ReqID       string `json:"req_id"`
	CreatedAtMs int64  `json:"created_at_ms"`
}

type RoundtableDivergencePosition struct {
	Seat      string `json:"seat"`
	ColorSlot string `json:"color_slot"`
	Stance    string `json:"stance"`
}

type RoundtableDivergence struct {
	Point     string                         `json:"point"`
	Positions []RoundtableDivergencePosition `json:"positions"`
}

// RoundtableSummaryCard is the structured convergence output rendered by Web & Android.
type RoundtableSummaryCard struct {
	Consensus             []string               `json:"consensus"`
	Divergences           []RoundtableDivergence `json:"divergences"`
	DecisionsNeeded       []string               `json:"decisions_needed"`
	RecommendedNextAction string                 `json:"recommended_next_action"`
	GeneratedBy           string                 `json:"generated_by"` // "voice_llm" | "rule_fallback"
}

// CollabRoundtable represents one controlled multi-model roundtable session.
type CollabRoundtable struct {
	RoundtableID    string                 `json:"roundtable_id"`
	Topic           string                 `json:"topic"`
	Mode            string                 `json:"mode"`   // "review" | "brainstorm"
	Status          string                 `json:"status"` // "RUNNING" | "CONVERGING" | "DONE" | "STOPPED" | "TIMED_OUT"
	CurrentRound    int                    `json:"current_round"`
	MaxRounds       int                    `json:"max_rounds"`
	AutoAdvance     bool                   `json:"auto_advance"`
	RoundTimeoutSec int                    `json:"round_timeout_sec"`
	RoundDeadlineMs int64                  `json:"round_deadline_ms"`
	CreatedAtMs     int64                  `json:"created_at_ms"`
	UpdatedAtMs     int64                  `json:"updated_at_ms"`
	Seats           []RoundtableSeat       `json:"seats"`
	Messages        []RoundtableMessage    `json:"messages"`
	SummaryCard     *RoundtableSummaryCard `json:"summary_card,omitempty"`
}

type createRoundtableRequest struct {
	Topic           string   `json:"topic"`
	Selectors       []string `json:"selectors"`
	Mode            string   `json:"mode"`
	MaxRounds       int      `json:"max_rounds"`
	AutoAdvance     bool     `json:"auto_advance"`
	RoundTimeoutSec int      `json:"round_timeout_sec"`
}

type stopRoundtableRequest struct {
	SendCtrlC bool `json:"send_ctrl_c"`
}

type roundtableDeliverResult struct {
	Delivered bool
	Queued    bool
	Err       error
}

type roundtableManager struct {
	mu             sync.Mutex
	persistMu      sync.Mutex
	path           string
	mgr            *agyManager
	getCachedTitle func(uint32) string
	items          map[string]*CollabRoundtable
	roundCancels   map[string]context.CancelFunc

	// Injectable hooks for deterministic unit tests (default to real implementations).
	nowFn           func() time.Time
	listTabsFn      func() []AgyTabSummary
	isAliveFn       func(uint32) bool
	getTranscriptFn func(convID string) (cachedTranscript, error)
	deliverSeatFn   func(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult
	sendCtrlCFn     func(wtPID uint32) error
	summarizeFn     func(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error)
	broadcastFn     func(event map[string]any)
}

func (m *roundtableManager) getParsedTranscript(convID string) (cachedTranscript, error) {
	if m != nil && m.getTranscriptFn != nil {
		return m.getTranscriptFn(convID)
	}
	if m == nil || m.mgr == nil {
		return cachedTranscript{}, errors.New("agy manager unavailable")
	}
	return m.mgr.getParsedTranscript(convID)
}

func newRoundtableManager(stateDir string, mgr *agyManager, getCachedTitle func(uint32) string) *roundtableManager {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = stateRootDir()
	}
	m := &roundtableManager{
		path:           filepath.Join(stateDir, "roundtables.json"),
		mgr:            mgr,
		getCachedTitle: getCachedTitle,
		items:          make(map[string]*CollabRoundtable),
		roundCancels:   make(map[string]context.CancelFunc),
		nowFn:          time.Now,
		isAliveFn:      isProcessAlive,
		sendCtrlCFn: func(wtPID uint32) error {
			return sendAgyControl(wtPID, "ctrl_c")
		},
	}
	m.listTabsFn = func() []AgyTabSummary {
		if m.mgr == nil {
			return nil
		}
		return m.mgr.listLiveTabsEnriched(m.getCachedTitle)
	}
	m.deliverSeatFn = m.defaultDeliverSeat
	m.summarizeFn = m.defaultSummarizeWithLLM
	m.broadcastFn = func(ev map[string]any) {
		if m.mgr != nil {
			if m.mgr.diag != nil {
				m.mgr.diag.broadcastJSON(ev)
			}
			m.mgr.broadcastEvent(ev)
		}
	}
	m.loadLocked()
	return m
}

func (m *roundtableManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *roundtableManager) loadLocked() {
	raw, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var disk struct {
		Roundtables []*CollabRoundtable `json:"roundtables"`
	}
	if json.Unmarshal(raw, &disk) != nil {
		return
	}
	for _, rt := range disk.Roundtables {
		if rt == nil || strings.TrimSpace(rt.RoundtableID) == "" {
			continue
		}
		if rt.Seats == nil {
			rt.Seats = []RoundtableSeat{}
		}
		if rt.Messages == nil {
			rt.Messages = []RoundtableMessage{}
		}
		m.items[rt.RoundtableID] = rt
	}
}

// snapshotForPersistLocked builds a deep-copied slice for lock-free disk serialization.
// Caller MUST hold m.mu; NEVER perform disk I/O while holding m.mu.
func (m *roundtableManager) snapshotForPersistLocked() []*CollabRoundtable {
	list := make([]*CollabRoundtable, 0, len(m.items))
	for _, rt := range m.items {
		if rt != nil {
			list = append(list, rt)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAtMs > list[j].UpdatedAtMs
	})
	if len(list) > roundtableMaxPersisted {
		keep := make([]*CollabRoundtable, 0, roundtableMaxPersisted)
		for _, rt := range list {
			if len(keep) < roundtableMaxPersisted {
				keep = append(keep, rt)
			} else {
				delete(m.items, rt.RoundtableID)
			}
		}
		list = keep
	}
	snaps := make([]*CollabRoundtable, 0, len(list))
	for _, rt := range list {
		snaps = append(snaps, cloneRoundtable(rt))
	}
	return snaps
}

// persist writes the latest roundtable state to disk under persistMu (lock order: persistMu -> m.mu)
// so atomicWriteFile NEVER runs while holding m.mu and concurrent writes never overwrite newer state.
func (m *roundtableManager) persist() {
	if m == nil || strings.TrimSpace(m.path) == "" {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	list := m.snapshotForPersistLocked()
	m.mu.Unlock()

	disk := struct {
		Roundtables []*CollabRoundtable `json:"roundtables"`
	}{Roundtables: list}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(m.path, append(raw, '\n'))
}

func cloneRoundtable(rt *CollabRoundtable) *CollabRoundtable {
	if rt == nil {
		return nil
	}
	cp := *rt
	cp.Seats = append([]RoundtableSeat(nil), rt.Seats...)
	cp.Messages = append([]RoundtableMessage(nil), rt.Messages...)
	if rt.SummaryCard != nil {
		sc := *rt.SummaryCard
		sc.Consensus = append([]string(nil), rt.SummaryCard.Consensus...)
		sc.DecisionsNeeded = append([]string(nil), rt.SummaryCard.DecisionsNeeded...)
		if len(rt.SummaryCard.Divergences) > 0 {
			sc.Divergences = make([]RoundtableDivergence, len(rt.SummaryCard.Divergences))
			for i, d := range rt.SummaryCard.Divergences {
				sc.Divergences[i] = RoundtableDivergence{
					Point:     d.Point,
					Positions: append([]RoundtableDivergencePosition(nil), d.Positions...),
				}
			}
		}
		cp.SummaryCard = &sc
	}
	return &cp
}

func (m *roundtableManager) emitUpdate(rt *CollabRoundtable) {
	if m == nil || rt == nil {
		return
	}
	latestMsgID := ""
	if n := len(rt.Messages); n > 0 {
		latestMsgID = rt.Messages[n-1].MsgID
	}
	ev := map[string]any{
		"type":          "roundtable_updated",
		"roundtable_id": rt.RoundtableID,
		"status":        rt.Status,
		"current_round": rt.CurrentRound,
		"seats":         append([]RoundtableSeat(nil), rt.Seats...),
		"latest_msg_id": latestMsgID,
	}
	if m.broadcastFn != nil {
		m.broadcastFn(ev)
	}
	if m.mgr != nil {
		m.mgr.notify()
	}
}

func roundtableReqID(rtID string, round int, seatNum int) string {
	idPart := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(rtID), "rt_"))
	return fmt.Sprintf("RT-%s-R%d-S%d", idPart, round, seatNum)
}

func roundtableReqPrefix(rtID string) string {
	idPart := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(rtID), "rt_"))
	return fmt.Sprintf("RT-%s-", idPart)
}

var (
	roundtableReqIDRe       = regexp.MustCompile(`(?i)\bRT-([0-9A-F]{6,16})-R(\d+)-S(\d+)\b`)
	roundtableDoneTagTextRe = regexp.MustCompile(`(?i)^\s*\[\s*DONE\s+(RT-[0-9A-F]{6,16}-R\d+-S\d+)\s*\]`)
)

func parseRoundtableDoneFromText(text string) (string, bool) {
	m := roundtableDoneTagTextRe.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 2 {
		return "", false
	}
	return strings.ToUpper(m[1]), true
}

func parseRoundtableReqID(reqID string) (rtID string, round int, seatID string, ok bool) {
	m := roundtableReqIDRe.FindStringSubmatch(strings.TrimSpace(reqID))
	if len(m) != 4 {
		return "", 0, "", false
	}
	r, err1 := strconv.Atoi(m[2])
	s, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || r <= 0 || s <= 0 {
		return "", 0, "", false
	}
	return "rt_" + strings.ToLower(m[1]), r, fmt.Sprintf("s%d", s), true
}

func defaultSeatColorSlot(idx int) string {
	palette := []string{"indigo", "amber", "emerald", "sky", "rose"}
	return palette[idx%len(palette)]
}

func (m *roundtableManager) resolveSeats(selectors []string) ([]RoundtableSeat, string, string) {
	tabs := m.listTabsFn()
	isAlive := m.isAliveFn
	if isAlive == nil {
		isAlive = isProcessAlive
	}
	seenKey := make(map[string]bool)
	seats := make([]RoundtableSeat, 0, len(selectors))

	for _, rawSel := range selectors {
		sel := strings.TrimSpace(rawSel)
		if sel == "" {
			continue
		}
		// Cross-host selector "@host/session": Fail-Closed in v1 until federated roundtable dispatch is wired.
		if _, _, isCross := ParseCrossHostSelector(sel); isCross {
			return nil, "cross_host_seat_not_ready", fmt.Sprintf("跨主机席位 %s 暂未开启圆桌直投，v1 请选择本机活跃会话", sel)
		}

		target, _, err := matchPeerTarget(tabs, sel)
		if err != nil || target == nil {
			return nil, "seat_not_found", fmt.Sprintf("未找到活跃席位 %q: %v", sel, err)
		}
		if target.WTPID == 0 || !isAlive(target.WTPID) {
			return nil, "seat_not_alive", fmt.Sprintf("席位 %q (pid=%d) 已退出，无法加入圆桌", sel, target.WTPID)
		}
		key := fmt.Sprintf("local:%d", target.WTPID)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		idx := len(seats) + 1

		alias := strings.TrimSpace(target.Alias)
		roleBadge := ""
		colorSlot := ""
		if target.Role != nil {
			roleBadge = strings.TrimSpace(target.Role.Badge)
			if roleBadge == "" {
				roleBadge = strings.TrimSpace(target.Role.Name)
			}
			colorSlot = strings.TrimSpace(target.Role.Color)
		}
		if alias == "" {
			if ml := strings.TrimSpace(target.MentionLabel); ml != "" {
				alias = ml
			} else if roleBadge != "" {
				alias = roleBadge
			} else if sc := peerShortCode(target.ConversationID); sc != "" {
				alias = "#" + sc
			} else {
				alias = fmt.Sprintf("pid:%d", target.WTPID)
			}
		}
		if roleBadge == "" {
			roleBadge = alias
		}
		if colorSlot == "" {
			colorSlot = defaultSeatColorSlot(idx - 1)
		}
		sc := peerShortCode(target.ConversationID)
		if sc != "" {
			sc = "#" + sc
		}
		baseline := 0
		if isValidConvID(target.ConversationID) {
			if parsed, perr := m.getParsedTranscript(target.ConversationID); perr == nil {
				baseline = len(parsed.items)
			}
		}
		seats = append(seats, RoundtableSeat{
			SeatID:         fmt.Sprintf("s%d", idx),
			WTPID:          target.WTPID,
			ConversationID: target.ConversationID,
			ShortCode:      sc,
			Alias:          alias,
			RoleBadge:      roleBadge,
			ColorSlot:      colorSlot,
			Provider:       target.Provider,
			State:          roundtableSeatPending,
			BaselineItems:  baseline,
		})
	}

	if len(seats) < roundtableMinSeats || len(seats) > roundtableMaxSeats {
		return nil, "invalid_seats", fmt.Sprintf("圆桌有效席位须在 %d~%d 之间（当前去重后 %d 个）", roundtableMinSeats, roundtableMaxSeats, len(seats))
	}
	return seats, "", ""
}

func formatRoundtableSeatPrompt(rt *CollabRoundtable, seat RoundtableSeat, round int, reqID string, prevRoundContext string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] 【iFlyTerm 多模型圆桌 · 第 %d/%d 轮】\n", reqID, round, rt.MaxRounds)
	if rt.Mode == roundtableModeReview {
		sb.WriteString("【只读评审约束】当前处于圆桌只读评审模式：仅输出你的独立观点、源码文件/行号证据与结论；严禁修改源码、严禁执行写操作、严禁向其他会话发起级联新 REQ。\n")
	} else {
		sb.WriteString("【受控头脑风暴】请给出清晰结构化建议，严禁修改源码或向其他会话发起级联新 REQ。\n")
	}
	fmt.Fprintf(&sb, "【议题】%s\n", rt.Topic)
	if strings.TrimSpace(prevRoundContext) != "" {
		fmt.Fprintf(&sb, "\n【上一轮各席观点摘要】\n%s\n", prevRoundContext)
		sb.WriteString("\n请基于上一轮观点进行交叉评审：明确你的共识点、分歧点与最终建议。\n")
	} else {
		sb.WriteString("\n请给出你的独立分析、关键风险/证据与明确建议。\n")
	}
	fmt.Fprintf(&sb, "回复首行请携带 [%s]（如 [DONE %s]）以便圆桌自动归集。", reqID, reqID)
	return sb.String()
}

func (m *roundtableManager) defaultDeliverSeat(ctx context.Context, seat RoundtableSeat, reqID, prompt string, env *PeerEnvelope) roundtableDeliverResult {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return roundtableDeliverResult{Err: err}
		}
	}
	if m.mgr == nil {
		return roundtableDeliverResult{Err: errors.New("agy manager unavailable")}
	}
	if seat.HostHandle != "" {
		return roundtableDeliverResult{Err: errors.New("跨主机圆桌席位需通过联邦通道发送")}
	}
	if busy, _ := m.mgr.inspectLocalPeerMainBusy(seat.ConversationID, seat.WTPID, m.getCachedTitle); busy {
		_, _, _, qerr := m.mgr.getPeerMailbox().Enqueue(seat.ConversationID, seat.WTPID, prompt, "", env, nil)
		if qerr != nil {
			return roundtableDeliverResult{Err: qerr}
		}
		m.mgr.notify()
		return roundtableDeliverResult{Queued: true}
	}
	res, err := m.mgr.dispatchDirectPrompt(ctx, seat.ConversationID, seat.WTPID, prompt, "", "", env, m.getCachedTitle)
	if err != nil {
		return roundtableDeliverResult{Err: err}
	}
	return roundtableDeliverResult{Delivered: res.Delivered}
}

func (m *roundtableManager) removeQueuedPromptByReqID(seat RoundtableSeat, reqID string) int {
	if m.mgr == nil || seat.HostHandle != "" || strings.TrimSpace(reqID) == "" {
		return 0
	}
	removedCount := m.mgr.getPeerMailbox().RemoveByReqID(seat.ConversationID, seat.WTPID, reqID)
	if m.mgr.queues != nil {
		for _, qItem := range m.mgr.queues.List(seat.ConversationID, seat.WTPID) {
			matches := false
			if qItem.PeerEnvelope != nil && strings.EqualFold(strings.TrimSpace(qItem.PeerEnvelope.ReqID), reqID) {
				matches = true
			} else if strings.Contains(strings.ToUpper(qItem.Text), "["+strings.ToUpper(reqID)+"]") {
				matches = true
			}
			if matches {
				if _, removed, _ := m.mgr.queues.Remove(seat.ConversationID, seat.WTPID, qItem.ID); removed {
					removedCount++
				}
			}
		}
	}
	return removedCount
}

func (m *roundtableManager) snapshotBaselinesOutsideLock(seats []RoundtableSeat) map[string]int {
	out := make(map[string]int, len(seats))
	if m == nil || (m.mgr == nil && m.getTranscriptFn == nil) {
		return out
	}
	for _, s := range seats {
		if s.HostHandle != "" || !isValidConvID(s.ConversationID) {
			continue
		}
		if parsed, perr := m.getParsedTranscript(s.ConversationID); perr == nil {
			out[s.SeatID] = len(parsed.items)
		}
	}
	return out
}

func (m *roundtableManager) fanOutRoundLocked(ctx context.Context, rt *CollabRoundtable, round int, prevCtx string, baselines map[string]int) {
	nowMs := m.now().UnixMilli()
	rt.CurrentRound = round
	rt.RoundDeadlineMs = nowMs + int64(rt.RoundTimeoutSec)*1000
	rt.UpdatedAtMs = nowMs

	type dispatchTask struct {
		idx    int
		seat   RoundtableSeat
		reqID  string
		prompt string
		env    *PeerEnvelope
	}
	tasks := make([]dispatchTask, 0, len(rt.Seats))
	for i := range rt.Seats {
		seatNum := i + 1
		reqID := roundtableReqID(rt.RoundtableID, round, seatNum)
		rt.Seats[i].State = roundtableSeatThinking
		rt.Seats[i].LastReqID = reqID
		if baselines != nil {
			if b, ok := baselines[rt.Seats[i].SeatID]; ok {
				rt.Seats[i].BaselineItems = b
			}
		}
		prompt := formatRoundtableSeatPrompt(rt, rt.Seats[i], round, reqID, prevCtx)
		env := &PeerEnvelope{
			MsgID:       "rtmsg_" + randomHexToken(6),
			ReqID:       reqID,
			Kind:        "req",
			HopCount:    1,
			MaxHops:     1,
			CreatedAtMs: nowMs,
			TTLSec:      rt.RoundTimeoutSec + 60,
		}
		tasks = append(tasks, dispatchTask{
			idx:    i,
			seat:   rt.Seats[i],
			reqID:  reqID,
			prompt: prompt,
			env:    env,
		})
	}

	deliverFn := m.deliverSeatFn
	if deliverFn == nil {
		deliverFn = m.defaultDeliverSeat
	}
	rtID := rt.RoundtableID

	// Cancel any prior in-flight fan-out for this roundtable and create a fresh cancellable context
	// so POST /stop and POST /converge can immediately abort in-flight goroutines with zero residual deliveries.
	if m.roundCancels == nil {
		m.roundCancels = make(map[string]context.CancelFunc)
	}
	if prevCancel := m.roundCancels[rtID]; prevCancel != nil {
		prevCancel()
	}
	roundCtx, roundCancel := context.WithCancel(context.Background())
	m.roundCancels[rtID] = roundCancel

	// Fan out concurrently outside m.mu.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[roundtable] recovered panic in fanOut(%s R%d): %v", rtID, round, r)
			}
		}()
		var wg sync.WaitGroup
		for _, tk := range tasks {
			task := tk
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("[roundtable] recovered panic in seat deliver(%s): %v", task.reqID, r)
					}
				}()
				// Double-check state before calling deliverFn to prevent /stop race residual fan-out.
				m.mu.Lock()
				cur := m.items[rtID]
				stillActive := cur != nil && cur.Status == roundtableStatusRunning && cur.CurrentRound == round
				m.mu.Unlock()
				if !stillActive || roundCtx.Err() != nil {
					return
				}
				dCtx, cancel := context.WithTimeout(roundCtx, 10*time.Second)
				defer cancel()
				res := deliverFn(dCtx, task.seat, task.reqID, task.prompt, task.env)
				if res.Err != nil {
					log.Printf("[roundtable] seat deliver failed req=%s pid=%d: %v", task.reqID, task.seat.WTPID, res.Err)
				}
				// P0-2 TOCTOU closure: if POST /stop or POST /converge raced while deliverFn was
				// enqueuing into mgr.queues, retroactively remove the just-enqueued item by reqID.
				if res.Queued {
					m.mu.Lock()
					curAfter := m.items[rtID]
					stoppedOrMoved := curAfter == nil || curAfter.Status != roundtableStatusRunning || curAfter.CurrentRound != round
					m.mu.Unlock()
					if stoppedOrMoved {
						m.removeQueuedPromptByReqID(task.seat, task.reqID)
					}
				}
			}()
		}
		wg.Wait()
	}()
	_ = ctx
}

// Create validates guardrails, persists the roundtable, fans out Round 1 concurrently, and returns 201 payload.
func (m *roundtableManager) Create(ctx context.Context, req createRoundtableRequest) (*CollabRoundtable, int, string, string) {
	topic := strings.TrimSpace(req.Topic)
	if topic == "" {
		return nil, http.StatusBadRequest, "empty_topic", "圆桌议题不能为空"
	}
	if len(topic) > 4096 {
		return nil, http.StatusBadRequest, "topic_too_long", "圆桌议题长度超出 4 KB 限制"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = roundtableModeReview
	}
	if mode != roundtableModeReview && mode != roundtableModeBrainstorm {
		return nil, http.StatusBadRequest, "invalid_mode", "不支持的圆桌讨论模式"
	}
	maxRounds := req.MaxRounds
	if maxRounds == 0 {
		maxRounds = roundtableDefaultMaxRounds
	}
	if maxRounds < 1 || maxRounds > roundtableHardMaxRounds {
		return nil, http.StatusBadRequest, "invalid_max_rounds", fmt.Sprintf("讨论轮数须在 1~%d 之间", roundtableHardMaxRounds)
	}
	timeoutSec := req.RoundTimeoutSec
	if timeoutSec == 0 {
		timeoutSec = roundtableDefaultTimeoutSec
	}
	if timeoutSec < roundtableMinTimeoutSec || timeoutSec > roundtableMaxTimeoutSec {
		return nil, http.StatusBadRequest, "invalid_round_timeout", fmt.Sprintf("单轮超时时间须在 %d~%d 秒之间", roundtableMinTimeoutSec, roundtableMaxTimeoutSec)
	}

	seats, errCode, errMsg := m.resolveSeats(req.Selectors)
	if errCode != "" {
		return nil, http.StatusBadRequest, errCode, errMsg
	}

	nowMs := m.now().UnixMilli()
	rtID := "rt_" + randomHexToken(4)
	rt := &CollabRoundtable{
		RoundtableID:    rtID,
		Topic:           topic,
		Mode:            mode,
		Status:          roundtableStatusRunning,
		CurrentRound:    1,
		MaxRounds:       maxRounds,
		AutoAdvance:     req.AutoAdvance,
		RoundTimeoutSec: timeoutSec,
		RoundDeadlineMs: nowMs + int64(timeoutSec)*1000,
		CreatedAtMs:     nowMs,
		UpdatedAtMs:     nowMs,
		Seats:           seats,
		Messages: []RoundtableMessage{
			{
				MsgID:       "m_001",
				Round:       1,
				Kind:        "topic",
				Content:     sanitizeRoundtableContent(topic),
				CreatedAtMs: nowMs,
			},
		},
	}

	m.mu.Lock()
	m.items[rtID] = rt
	m.fanOutRoundLocked(ctx, rt, 1, "", nil)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persist()
	m.emitUpdate(snap)
	return snap, http.StatusCreated, "", ""
}

func sanitizeRoundtableContent(raw string) string {
	s := strings.TrimSpace(redactDoctorBundle(raw, nil))
	return truncateUTF8Bytes(s, roundtableMaxMsgBytes)
}

func (m *roundtableManager) evaluateTimeoutsLocked(rt *CollabRoundtable) bool {
	if rt == nil || rt.Status != roundtableStatusRunning {
		return false
	}
	nowMs := m.now().UnixMilli()
	changed := false
	if nowMs-rt.CreatedAtMs >= roundtableTotalTTL.Milliseconds() {
		for i := range rt.Seats {
			if rt.Seats[i].State == roundtableSeatPending || rt.Seats[i].State == roundtableSeatThinking {
				rt.Seats[i].State = roundtableSeatTimedOut
			}
		}
		rt.Status = roundtableStatusTimedOut
		rt.UpdatedAtMs = nowMs
		changed = true
	} else if rt.RoundDeadlineMs > 0 && nowMs >= rt.RoundDeadlineMs {
		for i := range rt.Seats {
			if rt.Seats[i].State == roundtableSeatPending || rt.Seats[i].State == roundtableSeatThinking {
				rt.Seats[i].State = roundtableSeatTimedOut
				changed = true
			}
		}
		if changed {
			rt.UpdatedAtMs = nowMs
		}
	}
	return changed
}

type transcriptReplyCandidate struct {
	rtID          string
	round         int
	seatID        string
	convID        string
	lastReqID     string
	baselineItems int
}

type harvestedSeatReply struct {
	cand       transcriptReplyCandidate
	content    string
	totalItems int
}

// extractRoundtableSeatReply strictly harvests only an assistant reply belonging to reqID:
//  1. If a user prompt containing reqID appears at/after baseline, harvest the latest finished
//     assistant item strictly AFTER that user prompt (prevents harvesting unrelated Stop replies
//     from a busy seat that just finished a prior task before its queued roundtable prompt ran).
//  2. Otherwise, ONLY accept a finished assistant item at/after baseline whose content explicitly
//     carries reqID.
func extractRoundtableSeatReply(items []AgyChatItem, baseline int, reqID string, runState string) (string, bool) {
	if baseline < 0 {
		baseline = 0
	}
	if len(items) <= baseline {
		return "", false
	}
	upperReqID := strings.ToUpper(strings.TrimSpace(reqID))
	if upperReqID == "" {
		return "", false
	}

	promptIdx := -1
	for j := len(items) - 1; j >= baseline; j-- {
		it := items[j]
		if it.Role == "user" && strings.Contains(strings.ToUpper(it.Content), upperReqID) {
			promptIdx = j
			break
		}
	}

	lastAssist := ""
	if promptIdx >= baseline {
		for j := len(items) - 1; j > promptIdx; j-- {
			it := items[j]
			if it.Role == "assistant" && it.Status != "running" && strings.TrimSpace(it.Content) != "" {
				lastAssist = strings.TrimSpace(it.Content)
				break
			}
		}
	} else {
		for j := len(items) - 1; j >= baseline; j-- {
			it := items[j]
			if it.Role == "assistant" && it.Status != "running" &&
				strings.TrimSpace(it.Content) != "" &&
				strings.Contains(strings.ToUpper(it.Content), upperReqID) {
				lastAssist = strings.TrimSpace(it.Content)
				break
			}
		}
	}
	if lastAssist == "" {
		return "", false
	}
	if runState == stateRunning && !strings.Contains(strings.ToUpper(lastAssist), upperReqID) {
		return "", false
	}
	return lastAssist, true
}

// collectTranscriptReplies inspects thinking seats OUTSIDE m.mu (avoiding disk I/O under lock),
// then briefly re-locks to idempotently commit harvested replies, triggers AutoAdvance (refreshing
// fresh per-seat BaselineItems outside m.mu) if eligible, and persists outside m.mu.
func (m *roundtableManager) collectTranscriptReplies(filterRTIDs map[string]bool) []*CollabRoundtable {
	if m == nil || (m.mgr == nil && m.getTranscriptFn == nil) {
		return nil
	}
	m.mu.Lock()
	var cands []transcriptReplyCandidate
	for _, rt := range m.items {
		if rt == nil || rt.Status != roundtableStatusRunning {
			continue
		}
		if len(filterRTIDs) > 0 && !filterRTIDs[rt.RoundtableID] {
			continue
		}
		for _, seat := range rt.Seats {
			if seat.State != roundtableSeatThinking || seat.HostHandle != "" || !isValidConvID(seat.ConversationID) {
				continue
			}
			cands = append(cands, transcriptReplyCandidate{
				rtID:          rt.RoundtableID,
				round:         rt.CurrentRound,
				seatID:        seat.SeatID,
				convID:        seat.ConversationID,
				lastReqID:     seat.LastReqID,
				baselineItems: seat.BaselineItems,
			})
		}
	}
	m.mu.Unlock()

	if len(cands) == 0 {
		return nil
	}

	// Perform transcript parsing completely outside m.mu.
	var harvested []harvestedSeatReply
	for _, c := range cands {
		parsed, err := m.getParsedTranscript(c.convID)
		if err != nil || len(parsed.items) <= c.baselineItems {
			continue
		}
		lastAssist, ok := extractRoundtableSeatReply(parsed.items, c.baselineItems, c.lastReqID, parsed.runState)
		if !ok {
			continue
		}
		harvested = append(harvested, harvestedSeatReply{
			cand:       c,
			content:    lastAssist,
			totalItems: len(parsed.items),
		})
	}
	if len(harvested) == 0 {
		return nil
	}

	type autoAdvanceCandidate struct {
		rtID  string
		round int
	}

	m.mu.Lock()
	changedIDs := make(map[string]bool)
	nowMs := m.now().UnixMilli()
	for _, h := range harvested {
		rt := m.items[h.cand.rtID]
		if rt == nil || rt.Status != roundtableStatusRunning || rt.CurrentRound != h.cand.round {
			continue
		}
		idx := -1
		for i := range rt.Seats {
			if rt.Seats[i].SeatID == h.cand.seatID &&
				rt.Seats[i].State == roundtableSeatThinking &&
				strings.EqualFold(rt.Seats[i].LastReqID, h.cand.lastReqID) {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		dup := false
		for _, existing := range rt.Messages {
			if existing.Round == h.cand.round && existing.SeatID == rt.Seats[idx].SeatID &&
				existing.ReqID != "" && strings.EqualFold(existing.ReqID, h.cand.lastReqID) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		kind := "opinion"
		if rt.CurrentRound > 1 {
			kind = "rebuttal"
		}
		rt.Messages = append(rt.Messages, RoundtableMessage{
			MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
			Round:       rt.CurrentRound,
			SeatID:      rt.Seats[idx].SeatID,
			Alias:       rt.Seats[idx].Alias,
			RoleBadge:   rt.Seats[idx].RoleBadge,
			ColorSlot:   rt.Seats[idx].ColorSlot,
			Kind:        kind,
			Content:     sanitizeRoundtableContent(h.content),
			ReqID:       rt.Seats[idx].LastReqID,
			CreatedAtMs: nowMs,
		})
		rt.Seats[idx].State = roundtableSeatReplied
		rt.Seats[idx].ReplyCount++
		rt.Seats[idx].BaselineItems = h.totalItems
		rt.UpdatedAtMs = nowMs
		changedIDs[rt.RoundtableID] = true
	}

	var updated []*CollabRoundtable
	var toAdvance []autoAdvanceCandidate
	updatedIndex := make(map[string]int, len(changedIDs))
	for rtID := range changedIDs {
		rt := m.items[rtID]
		if rt == nil {
			continue
		}
		if m.canAutoAdvanceLocked(rt) {
			toAdvance = append(toAdvance, autoAdvanceCandidate{rtID: rtID, round: rt.CurrentRound})
		}
		updatedIndex[rtID] = len(updated)
		updated = append(updated, cloneRoundtable(rt))
	}
	m.mu.Unlock()

	if len(changedIDs) > 0 && len(toAdvance) == 0 {
		m.persist()
	}
	advancedAny := false
	for _, adv := range toAdvance {
		if advSnap, ok := m.tryAutoAdvance(adv.rtID, adv.round); ok && advSnap != nil {
			advancedAny = true
			if idx, exists := updatedIndex[adv.rtID]; exists {
				updated[idx] = advSnap
			}
		}
	}
	if len(changedIDs) > 0 && len(toAdvance) > 0 && !advancedAny {
		m.persist()
	}
	return updated
}

// OnSeatStopped is triggered asynchronously from /api/agy/hook when a non-subagent session emits Stop,
// proactively harvesting its roundtable reply and broadcasting roundtable_updated.
func (m *roundtableManager) OnSeatStopped(wtPID uint32, convID string) {
	if m == nil || (wtPID == 0 && strings.TrimSpace(convID) == "") {
		return
	}
	cid := strings.TrimSpace(convID)
	m.mu.Lock()
	matched := make(map[string]bool)
	for _, rt := range m.items {
		if rt == nil || rt.Status != roundtableStatusRunning {
			continue
		}
		for _, seat := range rt.Seats {
			if seat.State != roundtableSeatThinking || seat.HostHandle != "" {
				continue
			}
			if (wtPID > 0 && seat.WTPID == wtPID) || (cid != "" && strings.EqualFold(seat.ConversationID, cid)) {
				matched[rt.RoundtableID] = true
				break
			}
		}
	}
	m.mu.Unlock()
	if len(matched) == 0 {
		return
	}
	for _, snap := range m.collectTranscriptReplies(matched) {
		m.emitUpdate(snap)
	}
}

func (m *roundtableManager) canAutoAdvanceLocked(rt *CollabRoundtable) bool {
	if rt == nil || !rt.AutoAdvance || rt.Status != roundtableStatusRunning || rt.CurrentRound >= rt.MaxRounds {
		return false
	}
	if len(rt.Seats) == 0 {
		return false
	}
	for _, seat := range rt.Seats {
		if seat.State != roundtableSeatReplied {
			return false
		}
	}
	return true
}

// tryAutoAdvance refreshes each seat's transcript BaselineItems OUTSIDE m.mu before advancing
// to expectedRound+1 so R1 replies can NEVER be re-harvested as R2 replies.
func (m *roundtableManager) tryAutoAdvance(rtID string, expectedRound int) (*CollabRoundtable, bool) {
	m.mu.Lock()
	rt := m.items[rtID]
	if !m.canAutoAdvanceLocked(rt) || rt.CurrentRound != expectedRound {
		m.mu.Unlock()
		return nil, false
	}
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	m.mu.Unlock()

	baselines := m.snapshotBaselinesOutsideLock(seatsCopy)

	m.mu.Lock()
	rt = m.items[rtID]
	if !m.canAutoAdvanceLocked(rt) || rt.CurrentRound != expectedRound {
		m.mu.Unlock()
		return nil, false
	}
	prevCtx := buildPrevRoundSummaryContext(rt, rt.CurrentRound)
	m.fanOutRoundLocked(context.Background(), rt, rt.CurrentRound+1, prevCtx, baselines)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persist()
	return snap, true
}

// OnPeerReply records a seat reply arriving via peer send (`[DONE RT-<id>-R<n>-S<idx>] ...`).
// When enforceSender is true, local seat replies MUST match srcPID or srcConvID to prevent spoofing.
func (m *roundtableManager) OnPeerReply(reqID, content string, srcPID uint32, srcConvID string, enforceSender bool) bool {
	if m == nil {
		return false
	}
	rtID, round, seatID, ok := parseRoundtableReqID(reqID)
	if !ok {
		return false
	}
	return m.RecordSeatReply(rtID, round, seatID, reqID, content, srcPID, srcConvID, enforceSender)
}

func (m *roundtableManager) RecordSeatReply(rtID string, round int, seatID, reqID, content string, srcPID uint32, srcConvID string, enforceSender bool) bool {
	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil || rt.Status != roundtableStatusRunning {
		m.mu.Unlock()
		return false
	}
	// Strictly require reply round to match current active round (prevent stale R1 / forged R99 pollution).
	if round != rt.CurrentRound {
		m.mu.Unlock()
		return false
	}
	idx := -1
	for i := range rt.Seats {
		if rt.Seats[i].SeatID == seatID && strings.EqualFold(rt.Seats[i].LastReqID, reqID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return false
	}
	// Sender authenticity check for local seats: prevent another session from spoofing a seat's reply.
	if enforceSender && rt.Seats[idx].HostHandle == "" {
		pidMatch := srcPID > 0 && rt.Seats[idx].WTPID > 0 && srcPID == rt.Seats[idx].WTPID
		cidMatch := strings.TrimSpace(srcConvID) != "" && rt.Seats[idx].ConversationID != "" &&
			strings.EqualFold(strings.TrimSpace(srcConvID), strings.TrimSpace(rt.Seats[idx].ConversationID))
		if !pidMatch && !cidMatch {
			m.mu.Unlock()
			return false
		}
	}
	// Idempotent check: avoid duplicate message for the exact same (round, seatID, reqID).
	for _, existing := range rt.Messages {
		if existing.Round == round && existing.SeatID == rt.Seats[idx].SeatID && existing.ReqID != "" && strings.EqualFold(existing.ReqID, reqID) {
			m.mu.Unlock()
			return true
		}
	}
	nowMs := m.now().UnixMilli()
	kind := "opinion"
	if round > 1 {
		kind = "rebuttal"
	}
	rt.Messages = append(rt.Messages, RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       round,
		SeatID:      rt.Seats[idx].SeatID,
		Alias:       rt.Seats[idx].Alias,
		RoleBadge:   rt.Seats[idx].RoleBadge,
		ColorSlot:   rt.Seats[idx].ColorSlot,
		Kind:        kind,
		Content:     sanitizeRoundtableContent(content),
		ReqID:       reqID,
		CreatedAtMs: nowMs,
	})
	rt.Seats[idx].State = roundtableSeatReplied
	rt.Seats[idx].ReplyCount++
	rt.UpdatedAtMs = nowMs
	shouldAdvance := m.canAutoAdvanceLocked(rt)
	curRound := rt.CurrentRound
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	if shouldAdvance {
		if advSnap, ok := m.tryAutoAdvance(rtID, curRound); ok && advSnap != nil {
			snap = advSnap
		} else {
			m.persist()
		}
	} else {
		m.persist()
	}

	m.emitUpdate(snap)
	return true
}

func (m *roundtableManager) List(activeOnly bool, limit int) []*CollabRoundtable {
	if limit <= 0 || limit > roundtableMaxPersisted {
		limit = 20
	}
	harvestedSnaps := m.collectTranscriptReplies(nil)

	m.mu.Lock()
	var updated []*CollabRoundtable
	updated = append(updated, harvestedSnaps...)
	list := make([]*CollabRoundtable, 0, len(m.items))
	timeoutChanged := false
	for _, rt := range m.items {
		if rt == nil {
			continue
		}
		if m.evaluateTimeoutsLocked(rt) {
			timeoutChanged = true
			updated = append(updated, cloneRoundtable(rt))
		}
		if activeOnly && rt.Status != roundtableStatusRunning && rt.Status != roundtableStatusConverging {
			continue
		}
		list = append(list, cloneRoundtable(rt))
	}
	m.mu.Unlock()

	if timeoutChanged {
		m.persist()
	}
	for _, u := range updated {
		m.emitUpdate(u)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAtMs > list[j].UpdatedAtMs
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

func (m *roundtableManager) Get(id string) (*CollabRoundtable, bool) {
	rtID := strings.TrimSpace(id)
	harvested := m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, false
	}
	changed := len(harvested) > 0
	timeoutChanged := m.evaluateTimeoutsLocked(rt)
	if timeoutChanged {
		changed = true
	}
	snap := cloneRoundtable(rt)
	m.mu.Unlock()
	if timeoutChanged {
		m.persist()
	}
	if changed {
		m.emitUpdate(snap)
	}
	return snap, true
}

func buildPrevRoundSummaryContext(rt *CollabRoundtable, prevRound int) string {
	var sb strings.Builder
	for _, msg := range rt.Messages {
		if msg.Round != prevRound || (msg.Kind != "opinion" && msg.Kind != "rebuttal") {
			continue
		}
		fmt.Fprintf(&sb, "- @%s (%s): %s\n", msg.Alias, msg.RoleBadge, msg.Content)
	}
	return truncateUTF8Bytes(strings.TrimSpace(sb.String()), roundtableMaxNextCtxBytes)
}

func (m *roundtableManager) NextRound(ctx context.Context, id string) (*CollabRoundtable, int, string, string) {
	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	m.mu.Unlock()

	baselines := m.snapshotBaselinesOutsideLock(seatsCopy)

	m.mu.Lock()
	rt = m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	timeoutChanged := m.evaluateTimeoutsLocked(rt)
	if rt.Status != roundtableStatusRunning {
		st := rt.Status
		m.mu.Unlock()
		if timeoutChanged {
			m.persist()
		}
		return nil, http.StatusConflict, "invalid_state", fmt.Sprintf("当前圆桌状态为 %s，无法推进下一轮", st)
	}
	if rt.CurrentRound >= rt.MaxRounds {
		m.mu.Unlock()
		if timeoutChanged {
			m.persist()
		}
		return nil, http.StatusConflict, "max_rounds_reached", fmt.Sprintf("已达到最大轮次上限 (%d/%d)，请调用 /converge 收敛", rt.CurrentRound, rt.MaxRounds)
	}
	prevCtx := buildPrevRoundSummaryContext(rt, rt.CurrentRound)
	m.fanOutRoundLocked(ctx, rt, rt.CurrentRound+1, prevCtx, baselines)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persist()
	m.emitUpdate(snap)
	return snap, http.StatusOK, "", ""
}

func collectBlockedLoopbackPortsForRoundtable(stateDir string) []uint16 {
	seen := make(map[uint16]bool)
	addPort := func(p int) {
		if p > 0 && p <= 65535 {
			seen[uint16(p)] = true
		}
	}
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if info, ok := discoverLocalWebInfoFromDir(dir); ok {
			addPort(info.Port)
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "web.json")); err == nil {
			var w struct {
				Port int `json:"port"`
			}
			if json.Unmarshal(raw, &w) == nil {
				addPort(w.Port)
			}
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "admin.json")); err == nil {
			var ai adminInfoFile
			if json.Unmarshal(raw, &ai) == nil && ai.Addr != "" {
				if _, pStr, err := net.SplitHostPort(ai.Addr); err == nil {
					if p, err := strconv.Atoi(pStr); err == nil {
						addPort(p)
					}
				}
			}
		}
	}
	addDir(stateDir)
	addDir(stateRootDir())
	if info, alive := readRunningWebDaemonInfo(); alive {
		addPort(info.Port)
	}
	ports := make([]uint16, 0, len(seen))
	for p := range seen {
		ports = append(ports, p)
	}
	return ports
}

func (m *roundtableManager) defaultSummarizeWithLLM(ctx context.Context, rt *CollabRoundtable) (*RoundtableSummaryCard, error) {
	cfg, err := loadVoiceConfig(VoiceCLIFlags{}, os.Getenv)
	if err != nil || strings.TrimSpace(cfg.APIBase) == "" || strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("voice llm not configured")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "议题: %s\n各席位观点:\n", rt.Topic)
	for _, msg := range rt.Messages {
		if msg.Kind == "opinion" || msg.Kind == "rebuttal" {
			fmt.Fprintf(&sb, "[第%d轮 @%s(%s)]: %s\n", msg.Round, msg.Alias, msg.RoleBadge, msg.Content)
		}
	}
	sysPrompt := `你是多模型技术评审汇总器。请仅根据提供的多方观点输出严格 JSON（禁止 Markdown 代码块）：
{"consensus":["共识1"],"divergences":[{"point":"分歧点","positions":[{"seat":"@角色","color_slot":"indigo","stance":"立场"}]}],"decisions_needed":["待拍板项"],"recommended_next_action":"下一步建议"}`
	msgs := []voiceMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: truncateUTF8Bytes(sb.String(), 8*1024)},
	}
	sumCtx, cancel := context.WithTimeout(ctx, roundtableConvergeLLMTimeout)
	defer cancel()
	// P0-1 & W3-P1-3: Use newVoiceConciergeManager(cfg, nil, nil) with explicit SetBlockedLoopbackPorts
	// so we inherit Proxy:nil, no-redirect, SSRF IP filtering, AND block local daemon/relay ports.
	vc := newVoiceConciergeManager(cfg, nil, nil)
	vc.SetBlockedLoopbackPorts(collectBlockedLoopbackPortsForRoundtable(filepath.Dir(m.path))...)
	if vc.httpClient != nil {
		defer vc.httpClient.CloseIdleConnections()
	}
	rawOut, err := vc.callUpstreamTextOnlyWithOpts(sumCtx, cfg, msgs, 700, 0.2)
	if err != nil {
		return nil, err
	}
	clean := strings.TrimSpace(rawOut)
	if idx := strings.Index(clean, "{"); idx >= 0 {
		if end := strings.LastIndex(clean, "}"); end > idx {
			clean = clean[idx : end+1]
		}
	}
	var card RoundtableSummaryCard
	if uerr := json.Unmarshal([]byte(clean), &card); uerr != nil {
		return nil, uerr
	}
	if card.Consensus == nil {
		card.Consensus = []string{}
	}
	if card.Divergences == nil {
		card.Divergences = []RoundtableDivergence{}
	}
	if card.DecisionsNeeded == nil {
		card.DecisionsNeeded = []string{}
	}
	card.GeneratedBy = "voice_llm"
	return &card, nil
}

func buildRuleFallbackSummaryCard(rt *CollabRoundtable) *RoundtableSummaryCard {
	card := &RoundtableSummaryCard{
		Consensus:       []string{},
		Divergences:     []RoundtableDivergence{},
		DecisionsNeeded: []string{},
		GeneratedBy:     "rule_fallback",
	}
	latestBySeat := make(map[string]RoundtableMessage)
	for _, msg := range rt.Messages {
		if msg.Kind == "opinion" || msg.Kind == "rebuttal" {
			latestBySeat[msg.SeatID] = msg
		}
	}

	positions := make([]RoundtableDivergencePosition, 0, len(rt.Seats))
	repliedCount := 0
	timedOutCount := 0
	for _, seat := range rt.Seats {
		if msg, ok := latestBySeat[seat.SeatID]; ok {
			repliedCount++
			firstLine := strings.TrimSpace(strings.Split(strings.ReplaceAll(msg.Content, "\r\n", "\n"), "\n")[0])
			if len([]rune(firstLine)) > 120 {
				firstLine = string([]rune(firstLine)[:120]) + "…"
			}
			positions = append(positions, RoundtableDivergencePosition{
				Seat:      "@" + seat.Alias,
				ColorSlot: seat.ColorSlot,
				Stance:    firstLine,
			})
		} else if seat.State == roundtableSeatTimedOut {
			timedOutCount++
		}
	}

	if repliedCount > 0 {
		card.Consensus = append(card.Consensus, fmt.Sprintf("已完成 %d/%d 个席位的观点采集（共 %d 轮）", repliedCount, len(rt.Seats), rt.CurrentRound))
		card.Divergences = append(card.Divergences, RoundtableDivergence{
			Point:     "各席位核心观点摘要（自动规则提取）",
			Positions: positions,
		})
	} else {
		card.Consensus = append(card.Consensus, "尚无席位返回有效观点")
	}
	if timedOutCount > 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, fmt.Sprintf("%d 个席位本轮超时，请决定是否补充追问或直接采纳已有意见", timedOutCount))
	}
	if len(card.DecisionsNeeded) == 0 {
		card.DecisionsNeeded = append(card.DecisionsNeeded, "请结合以上观点确认最终方案")
	}
	card.RecommendedNextAction = "核对各席位观点后进入具体实现或关闭圆桌"
	return card
}

func (m *roundtableManager) cancelQueuedRoundtablePrompts(seats []RoundtableSeat, prefix string) int {
	if m == nil || m.mgr == nil || strings.TrimSpace(prefix) == "" {
		return 0
	}
	cancelledQueued := 0
	upperPrefix := strings.ToUpper(prefix)
	mb := m.mgr.peekPeerMailbox()
	for _, seat := range seats {
		if seat.HostHandle != "" {
			continue
		}
		if mb != nil {
			cancelledQueued += mb.RemoveByReqPrefix(seat.ConversationID, seat.WTPID, prefix)
		}
		if m.mgr.queues == nil {
			continue
		}
		for _, qItem := range m.mgr.queues.List(seat.ConversationID, seat.WTPID) {
			matches := false
			if qItem.PeerEnvelope != nil && strings.HasPrefix(strings.ToUpper(qItem.PeerEnvelope.ReqID), upperPrefix) {
				matches = true
			} else if strings.Contains(strings.ToUpper(qItem.Text), "["+upperPrefix) {
				matches = true
			}
			if matches {
				if _, removed, _ := m.mgr.queues.Remove(seat.ConversationID, seat.WTPID, qItem.ID); removed {
					cancelledQueued++
				}
			}
		}
	}
	return cancelledQueued
}

func (m *roundtableManager) Converge(ctx context.Context, id string) (*CollabRoundtable, int, string, string) {
	rtID := strings.TrimSpace(id)
	_ = m.collectTranscriptReplies(map[string]bool{rtID: true})

	m.mu.Lock()
	rt := m.items[rtID]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	if rt.Status == roundtableStatusStopped {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_stopped", "圆桌已急停，无法收敛"
	}
	if rt.Status == roundtableStatusConverging {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_converging", "圆桌正在收敛中，请勿重复提交"
	}
	if rt.Status == roundtableStatusDone {
		m.mu.Unlock()
		return nil, http.StatusConflict, "already_done", "圆桌已完成收敛"
	}
	m.evaluateTimeoutsLocked(rt)
	// P0-2: Cancel any in-flight round fan-out goroutines upon entering CONVERGING.
	if cancel := m.roundCancels[rt.RoundtableID]; cancel != nil {
		cancel()
		delete(m.roundCancels, rt.RoundtableID)
	}
	rt.Status = roundtableStatusConverging
	rt.UpdatedAtMs = m.now().UnixMilli()
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	prefix := roundtableReqPrefix(rt.RoundtableID)
	snapForLLM := cloneRoundtable(rt)
	m.mu.Unlock()

	// W3-P1-3: Purge any unsent queued roundtable prompts immediately when entering CONVERGING.
	m.cancelQueuedRoundtablePrompts(seatsCopy, prefix)
	m.persist()
	m.emitUpdate(snapForLLM)

	sumFn := m.summarizeFn
	if sumFn == nil {
		sumFn = m.defaultSummarizeWithLLM
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sumCtx, cancel := context.WithTimeout(ctx, roundtableConvergeLLMTimeout)
	card, err := sumFn(sumCtx, snapForLLM)
	cancel()
	if err != nil || card == nil {
		card = buildRuleFallbackSummaryCard(snapForLLM)
	}

	m.mu.Lock()
	rt = m.items[strings.TrimSpace(id)]
	if rt == nil {
		m.mu.Unlock()
		return nil, http.StatusNotFound, "not_found", "圆桌会话不存在"
	}
	// Guard against concurrent Stop while LLM was summarizing.
	if rt.Status == roundtableStatusStopped {
		snap := cloneRoundtable(rt)
		m.mu.Unlock()
		return snap, http.StatusConflict, "already_stopped", "圆桌在收敛期间已被急停"
	}
	nowMs := m.now().UnixMilli()
	rt.SummaryCard = card
	rt.Status = roundtableStatusDone
	rt.UpdatedAtMs = nowMs
	summaryText := fmt.Sprintf("【圆桌收敛结论】共识 %d 项，分歧 %d 项，建议下一步：%s",
		len(card.Consensus), len(card.Divergences), card.RecommendedNextAction)
	rt.Messages = append(rt.Messages, RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       rt.CurrentRound,
		Kind:        "summary",
		Content:     sanitizeRoundtableContent(summaryText),
		CreatedAtMs: nowMs,
	})
	finalSnap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persist()
	m.emitUpdate(finalSnap)
	return finalSnap, http.StatusOK, "", ""
}

func (m *roundtableManager) Stop(id string, sendCtrlC bool) (*CollabRoundtable, int, int, int, string, string) {
	m.mu.Lock()
	rt := m.items[strings.TrimSpace(id)]
	if rt == nil {
		m.mu.Unlock()
		return nil, 0, 0, http.StatusNotFound, "not_found", "未找到指定圆桌会话"
	}
	nowMs := m.now().UnixMilli()
	var thinkingPIDs []uint32
	for i := range rt.Seats {
		if rt.Seats[i].State == roundtableSeatThinking && rt.Seats[i].HostHandle == "" && rt.Seats[i].WTPID > 0 {
			thinkingPIDs = append(thinkingPIDs, rt.Seats[i].WTPID)
		}
		if rt.Seats[i].State == roundtableSeatPending || rt.Seats[i].State == roundtableSeatThinking {
			rt.Seats[i].State = roundtableSeatStopped
		}
	}
	rt.Status = roundtableStatusStopped
	rt.UpdatedAtMs = nowMs
	if cancel := m.roundCancels[rt.RoundtableID]; cancel != nil {
		cancel()
		delete(m.roundCancels, rt.RoundtableID)
	}
	rt.Messages = append(rt.Messages, RoundtableMessage{
		MsgID:       fmt.Sprintf("m_%03d", len(rt.Messages)+1),
		Round:       rt.CurrentRound,
		Kind:        "system",
		Content:     "已触发圆桌全员急停，取消后续未发排队消息。",
		CreatedAtMs: nowMs,
	})
	seatsCopy := append([]RoundtableSeat(nil), rt.Seats...)
	prefix := roundtableReqPrefix(rt.RoundtableID)
	snap := cloneRoundtable(rt)
	m.mu.Unlock()

	m.persist()

	// Cancel any unsent queued roundtable prompts matching this roundtable's req_id prefix.
	cancelledQueued := m.cancelQueuedRoundtablePrompts(seatsCopy, prefix)

	ctrlCSent := 0
	if sendCtrlC && m.sendCtrlCFn != nil {
		for _, pid := range thinkingPIDs {
			if m.sendCtrlCFn(pid) == nil {
				ctrlCSent++
			}
		}
	}

	m.emitUpdate(snap)
	return snap, cancelledQueued, ctrlCSent, http.StatusOK, "", ""
}

// --- HTTP Routes ---

func isTempWebGatewayRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	ra, ok := RelayAuthFromContext(r.Context())
	return ok && (ra.IsWebGateway() || ra.Transport == RelayTransportWeb)
}

// enforceRoundtableActiveLockGuard blocks non-human loopback Bearer/Agent callers from
// creating, advancing, converging, or Ctrl+C-stopping roundtables while an active_fed_turn or
// voice-readonly-turn lock is held on this host (P2-1).
func enforceRoundtableActiveLockGuard(r *http.Request, mgr *agyManager) (int, string, string) {
	if !hasActiveNonExpiredFedTurn() && !hasAnyActiveVoiceReadOnlyTurn() {
		return 0, "", ""
	}
	var uiNonces *fedUINonceManager
	if mgr != nil {
		uiNonces = mgr.getUINonces()
	}
	if isVerifiedHumanBrowserOrMobile(r, uiNonces) {
		return 0, "", ""
	}
	return http.StatusForbidden, "forbidden_during_active_lock", "当前主机存在活跃受控/只读安全锁，禁止非人类调用方操作圆桌广播或发送中断键"
}

func registerCollabRoundtableRoutes(
	mux *http.ServeMux,
	checkAuth func(http.ResponseWriter, *http.Request) bool,
	rtMgr *roundtableManager,
) {
	if mux == nil || rtMgr == nil {
		return
	}

	writeRTJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux.HandleFunc("/api/collab/roundtables", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			activeOnly := r.URL.Query().Get("active") == "1" || strings.EqualFold(r.URL.Query().Get("active"), "true")
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			list := rtMgr.List(activeOnly, limit)
			writeRTJSON(w, http.StatusOK, map[string]any{
				"ok":          true,
				"roundtables": list,
			})
		case http.MethodPost:
			if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
				writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
			var req createRoundtableRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeRTJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "invalid_json", "error": "无效的 JSON 请求体"})
				return
			}
			if isTempWebGatewayRequest(r) {
				if len(req.Selectors) > roundtableTempWebMaxSeats || req.MaxRounds > roundtableTempWebMaxRounds || req.AutoAdvance {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持 3 席及以上并发派发、多轮或自动推进圆桌（最多支持 2 席单轮）",
					})
					return
				}
				if req.MaxRounds == 0 {
					req.MaxRounds = roundtableTempWebMaxRounds
				}
			}
			rt, status, errCode, errMsg := rtMgr.Create(r.Context(), req)
			if errCode != "" {
				writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
				return
			}
			writeRTJSON(w, status, map[string]any{
				"ok":         true,
				"roundtable": rt,
			})
		default:
			http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/collab/roundtables/", func(w http.ResponseWriter, r *http.Request) {
		if checkAuth != nil && !checkAuth(w, r) {
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/collab/roundtables/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
			http.NotFound(w, r)
			return
		}
		rtID := strings.TrimSpace(parts[0])

		if len(parts) == 1 {
			if r.Method != http.MethodGet {
				http.Error(w, "GET only", http.StatusMethodNotAllowed)
				return
			}
			rt, ok := rtMgr.Get(rtID)
			if !ok {
				writeRTJSON(w, http.StatusNotFound, map[string]any{"ok": false, "code": "not_found", "error": "未找到圆桌会话"})
				return
			}
			writeRTJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"roundtable": rt,
			})
			return
		}

		if len(parts) == 2 && r.Method == http.MethodPost {
			switch parts[1] {
			case "next":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				if isTempWebGatewayRequest(r) {
					rtMgr.mu.Lock()
					existingRT := rtMgr.items[rtID]
					tooManySeats := existingRT != nil && len(existingRT.Seats) > roundtableTempWebMaxSeats
					rtMgr.mu.Unlock()
					if tooManySeats {
						writeRTJSON(w, http.StatusForbidden, map[string]any{
							"ok":    false,
							"code":  "forbidden_in_temp_web",
							"error": "公网临时网页会话不支持推进 3 席及以上圆桌的并发派发",
						})
						return
					}
				}
				rt, status, errCode, errMsg := rtMgr.NextRound(r.Context(), rtID)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{"ok": true, "roundtable": rt})
				return
			case "converge":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				rt, status, errCode, errMsg := rtMgr.Converge(r.Context(), rtID)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{"ok": true, "roundtable": rt})
				return
			case "stop":
				if st, code, msg := enforceRoundtableActiveLockGuard(r, rtMgr.mgr); code != "" {
					writeRTJSON(w, st, map[string]any{"ok": false, "code": code, "error": msg})
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
				var req stopRoundtableRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				if isTempWebGatewayRequest(r) && req.SendCtrlC {
					writeRTJSON(w, http.StatusForbidden, map[string]any{
						"ok":    false,
						"code":  "forbidden_in_temp_web",
						"error": "公网临时网页会话不支持群发 Ctrl+C 中断终端，请使用普通急停",
					})
					return
				}
				rt, cancelledQ, ctrlCSent, status, errCode, errMsg := rtMgr.Stop(rtID, req.SendCtrlC)
				if errCode != "" {
					writeRTJSON(w, status, map[string]any{"ok": false, "code": errCode, "error": errMsg})
					return
				}
				writeRTJSON(w, status, map[string]any{
					"ok":               true,
					"roundtable":       rt,
					"cancelled_queued": cancelledQ,
					"ctrl_c_sent":      ctrlCSent,
				})
				return
			}
		}
		http.NotFound(w, r)
	})
}
