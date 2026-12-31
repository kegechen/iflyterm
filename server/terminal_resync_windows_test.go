//go:build windows

package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRawConsoleAsyncMouseProbeNeverBlocksHotPath(t *testing.T) {
	origIn := uint32(0x01f7)
	probeStarted := make(chan struct{}, 4)
	releaseProbe := make(chan struct{})
	var probeAllowed atomic.Bool
	probeAllowed.Store(true)

	var mu sync.Mutex
	var modeUpdates []uint32
	ctrl := &rawConsoleController{
		isConsole:        true,
		origIn:           origIn,
		policy:           mousePolicyAuto,
		altProbeInterval: 50 * time.Millisecond,
		forceAsyncProbe:  true,
		setModeFn: func(m uint32) {
			mu.Lock()
			modeUpdates = append(modeUpdates, m)
			mu.Unlock()
		},
		writeOutFn: func([]byte) {},
		allowAltMouseFn: func() bool {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-releaseProbe
			return probeAllowed.Load()
		},
	}
	defer ctrl.Restore()

	// Entering alt-screen must return immediately without blocking on the slow process-tree probe.
	start := time.Now()
	ctrl.WriteWithMouseSync([]byte("\x1b[?1049hTUI_OUTPUT"))
	elapsed := time.Since(start)
	if elapsed > 40*time.Millisecond {
		t.Fatalf("WriteWithMouseSync blocked on slow process probe: %v", elapsed)
	}

	// Confirm the async worker actually started the probe off the hot path.
	select {
	case <-probeStarted:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected async mouse probe worker to start")
	}

	// Unblock probe: async worker must enable mouse mode automatically once resolved.
	close(releaseProbe)
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.mu.Lock()
		on := ctrl.mouseOn
		ctrl.mu.Unlock()
		if on {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctrl.mu.Lock()
	gotOn := ctrl.mouseOn
	ctrl.mu.Unlock()
	if !gotOn {
		t.Fatalf("expected async probe to enable mouse mode after resolving allow=true")
	}

	// When allowlisted TUI vanishes without ?1049l, periodic async probe disables mouse mode
	// and clears stale altScreen automatically.
	probeAllowed.Store(false)
	deadline2 := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline2) {
		ctrl.mu.Lock()
		on := ctrl.mouseOn
		alt := ctrl.tracker.AltScreen()
		ctrl.mu.Unlock()
		if !on && !alt {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctrl.mu.Lock()
	finalOn := ctrl.mouseOn
	finalAlt := ctrl.tracker.AltScreen()
	ctrl.mu.Unlock()
	if finalOn || finalAlt {
		t.Fatalf("expected periodic async probe to recover stale alt-screen: mouseOn=%v altScreen=%v", finalOn, finalAlt)
	}

	mu.Lock()
	nModes := len(modeUpdates)
	mu.Unlock()
	if nModes < 2 {
		t.Fatalf("expected at least 2 console mode updates (on -> off), got %d", nModes)
	}
}

func TestRawConsoleAsyncMouseProbeDiscardsStaleResultAfterAltExit(t *testing.T) {
	origIn := uint32(0x01f7)
	probeStarted := make(chan struct{}, 4)
	releaseProbe := make(chan struct{})
	probeDone := make(chan struct{}, 4)
	var allowNext atomic.Bool
	allowNext.Store(true)

	ctrl := &rawConsoleController{
		isConsole:        true,
		origIn:           origIn,
		policy:           mousePolicyAuto,
		altProbeInterval: 500 * time.Millisecond,
		forceAsyncProbe:  true,
		setModeFn:        func(uint32) {},
		writeOutFn:       func([]byte) {},
		allowAltMouseFn: func() bool {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-releaseProbe
			v := allowNext.Load()
			select {
			case probeDone <- struct{}{}:
			default:
			}
			return v
		},
	}
	defer ctrl.Restore()

	// Enter alt-screen so async probe starts in-flight.
	ctrl.WriteWithMouseSync([]byte("\x1b[?1049h"))
	select {
	case <-probeStarted:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected async probe to start")
	}

	// Exit alt-screen BEFORE the in-flight probe completes -> bumps altProbeGen.
	ctrl.WriteWithMouseSync([]byte("\x1b[?1049l"))

	// Now unblock the stale probe returning allow=true.
	close(releaseProbe)
	select {
	case <-probeDone:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected probe to finish")
	}
	// Give worker a moment to finish post-probe lock check.
	time.Sleep(30 * time.Millisecond)

	if ctrl.altAllowAsync.Load() || ctrl.altAllowHasSample.Load() {
		t.Fatalf("stale in-flight probe result after alt-screen exit must be discarded: allow=%v hasSample=%v",
			ctrl.altAllowAsync.Load(), ctrl.altAllowHasSample.Load())
	}
	ctrl.mu.Lock()
	gotMouseOn := ctrl.mouseOn
	ctrl.mu.Unlock()
	if gotMouseOn {
		t.Fatalf("stale probe must not enable mouseOn outside alt-screen")
	}
}

func TestRawConsoleAsyncMouseProbeBackoffOnNonAllowlistedAltScreen(t *testing.T) {
	var probeCount atomic.Int32
	ctrl := &rawConsoleController{
		isConsole:          true,
		origIn:             uint32(0x01f7),
		policy:             mousePolicyAuto,
		altProbeInterval:   25 * time.Millisecond,
		altProbeBackoffMax: 200 * time.Millisecond,
		forceAsyncProbe:    true,
		setModeFn:          func(uint32) {},
		writeOutFn:         func([]byte) {},
		allowAltMouseFn: func() bool {
			probeCount.Add(1)
			return false
		},
	}
	defer ctrl.Restore()

	// Enter a non-allowlisted alt-screen TUI and stay idle for 320ms.
	// Without backoff (25ms flat), this would run ~12-13 probes; with backoff (25->25->50->100->200ms),
	// it must stabilize to <= 6 probes and remain mouse-off.
	ctrl.WriteWithMouseSync([]byte("\x1b[?1049hNON_MOUSE_TUI"))
	time.Sleep(320 * time.Millisecond)

	got := probeCount.Load()
	if got < 2 || got > 6 {
		t.Fatalf("expected backed-off probe count in [2..6] over 320ms, got %d", got)
	}

	ctrl.mu.Lock()
	eff := ctrl.effectiveProbeIntervalLocked()
	mouseOn := ctrl.mouseOn
	ctrl.mu.Unlock()
	if mouseOn {
		t.Fatalf("mouseOn must remain false for non-allowlisted alt-screen")
	}
	if eff <= 25*time.Millisecond {
		t.Fatalf("expected effectiveProbeIntervalLocked() to back off above 25ms, got %v", eff)
	}

	// Exiting and re-entering alt-screen resets backoff immediately for fast responsiveness.
	ctrl.WriteWithMouseSync([]byte("\x1b[?1049l"))
	ctrl.mu.Lock()
	resetEff := ctrl.effectiveProbeIntervalLocked()
	ctrl.mu.Unlock()
	if resetEff != 25*time.Millisecond {
		t.Fatalf("expected backoff reset to 25ms on alt-screen exit, got %v", resetEff)
	}
}
