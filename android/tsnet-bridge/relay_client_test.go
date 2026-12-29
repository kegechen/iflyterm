package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

func newTestYamuxPair(t *testing.T) (*yamux.Session, *yamux.Session) {
	t.Helper()
	c1, c2 := net.Pipe()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cli, err := yamux.Client(c1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := yamux.Server(c2, cfg)
	if err != nil {
		_ = cli.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
	})
	return cli, srv
}

func TestOpenStreamWakesAfterCooldownAndFastFailsDuringCooldown(t *testing.T) {
	mgr := newRelayTunnelManager(relayClientConfig{}, nil, nil, 1, nil)
	defer mgr.Close()

	var attempts atomic.Int32
	cliSess, srvSess := newTestYamuxPair(t)
	go func() {
		for {
			s, err := srvSess.AcceptStream()
			if err != nil {
				return
			}
			_ = s.Close()
		}
	}()

	mgr.dialFn = func() (*yamux.Session, *tls.Conn, *websocket.Conn, context.CancelFunc, string, error) {
		n := attempts.Add(1)
		if n == 1 {
			return nil, nil, nil, nil, "pc_offline", errors.New("pc offline")
		}
		return cliSess, nil, nil, nil, "", nil
	}

	mgr.Start()

	// Wait for initial dial attempt (attempt 1) to fail with pc_offline.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		seq := mgr.attemptSeq
		st := mgr.lastState
		mgr.mu.Unlock()
		if seq >= 1 && st == "pc_offline" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Immediately calling OpenStream within 3s cooldown must fast-fail without triggering a storm.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel1()
	if _, err := mgr.OpenStream(ctx1); err == nil {
		t.Fatal("expected immediate OpenStream during 3s pc_offline cooldown to fast-fail")
	}
	if attempts.Load() != 1 {
		t.Fatalf("expected cooldown to avoid extra dial attempt, got attempts=%d", attempts.Load())
	}

	// Simulate >3s elapsed since last failed attempt (PC came back online while sleeping in backoff).
	mgr.mu.Lock()
	mgr.lastAttemptAt = time.Now().Add(-5 * time.Second)
	mgr.mu.Unlock()

	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	stream, err := mgr.OpenStream(ctx2)
	if err != nil {
		t.Fatalf("expected OpenStream after cooldown to wake maintainLoop and succeed, got %v", err)
	}
	_ = stream.Close()
	if attempts.Load() != 2 {
		t.Fatalf("expected exactly 2 dial attempts, got %d", attempts.Load())
	}
}

func TestPokeNetworkNonBlockingAndNoStormOnProxyError(t *testing.T) {
	mgr := newRelayTunnelManager(relayClientConfig{}, nil, nil, 1, nil)
	defer mgr.Close()

	// When no session is active, proxy_error MUST NOT wake maintainLoop or consume explicit poke throttle.
	mgr.PokeNetwork("proxy_error")
	select {
	case <-mgr.pokeCh:
		t.Fatal("proxy_error with nil session must not wake maintainLoop")
	default:
	}

	// Explicit "available" arriving immediately after proxy_error MUST NOT be throttled!
	mgr.PokeNetwork("available")
	select {
	case <-mgr.pokeCh:
	default:
		t.Fatal("available poke immediately after proxy_error must wake maintainLoop")
	}
	mgr.mu.Lock()
	reset := mgr.resetBackoffPending
	mgr.resetBackoffPending = false
	mgr.mu.Unlock()
	if !reset {
		t.Fatal("explicit available poke must set resetBackoffPending=true")
	}

	// Explicit "force" poke MUST still wake maintainLoop immediately within 1.5s window.
	mgr.PokeNetwork("force")
	select {
	case <-mgr.pokeCh:
	default:
		t.Fatal("force poke with nil session must wake maintainLoop")
	}
	mgr.mu.Lock()
	reset = mgr.resetBackoffPending
	mgr.mu.Unlock()
	if !reset {
		t.Fatal("explicit force poke must set resetBackoffPending=true")
	}

	// With a stalled session whose Ping hangs, PokeNetwork must return immediately (non-blocking).
	c1, c2 := net.Pipe() // nothing reads c2, so yamux Ping will block until timeout
	defer c1.Close()
	defer c2.Close()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	stalledSess, err := yamux.Client(c1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stalledSess.Close()

	mgr.mu.Lock()
	mgr.sess = stalledSess
	mgr.lastPokeAt = time.Time{}
	mgr.mu.Unlock()

	start := time.Now()
	mgr.PokeNetwork("available")
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("PokeNetwork blocked caller for %v; expected async probe", elapsed)
	}
}
