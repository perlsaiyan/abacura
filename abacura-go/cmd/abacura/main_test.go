package main

import (
	"net/http"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

func TestUIEventPumpCoalescingAndImmediateFlush(t *testing.T) {
	uiEvents := make(chan engine.UIEvent, 256)
	closed := make(chan struct{})
	done := make(chan struct{})
	defer close(done)

	var mu sync.Mutex
	var msgs []tea.Msg
	send := func(m tea.Msg) {
		mu.Lock()
		msgs = append(msgs, m)
		mu.Unlock()
	}

	go runUIEventPump(send, uiEvents, closed, done, 30*time.Millisecond)

	// 1. First event after idle flushes immediately.
	uiEvents <- engine.UIEvent{Kind: engine.UIEventLine, Session: "pif", Raw: "line0"}
	time.Sleep(5 * time.Millisecond)

	// 2. Rapid burst of 25 lines within the 30ms window must coalesce into far fewer batches.
	for i := 0; i < 25; i++ {
		uiEvents <- engine.UIEvent{Kind: engine.UIEventLine, Session: "pif", Raw: "burst"}
		time.Sleep(500 * time.Microsecond)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		total := 0
		for _, m := range msgs {
			if bm, ok := m.(tui.EngineBatchMsg); ok {
				total += len(bm.Events)
			}
		}
		mu.Unlock()
		if total == 26 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	batchCount := len(msgs)
	totalEvents := 0
	for _, m := range msgs {
		bm, ok := m.(tui.EngineBatchMsg)
		if !ok {
			t.Fatalf("expected EngineBatchMsg, got %T", m)
		}
		totalEvents += len(bm.Events)
	}
	mu.Unlock()

	if totalEvents != 26 {
		t.Fatalf("expected 26 delivered events, got %d", totalEvents)
	}
	if batchCount > 4 {
		t.Fatalf("expected burst to coalesce into <=4 batches, got %d", batchCount)
	}

	// 3. Closing remote socket delivers UIEventQuit promptly.
	close(closed)
	deadline = time.Now().Add(500 * time.Millisecond)
	gotQuit := false
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, m := range msgs {
			if em, ok := m.(tui.EngineMsg); ok && em.Event.Kind == engine.UIEventQuit {
				gotQuit = true
				break
			}
		}
		mu.Unlock()
		if gotQuit {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !gotQuit {
		t.Fatalf("expected UIEventQuit after closed channel closed")
	}
}

func TestStartPprofLoopbackGuardAndServe(t *testing.T) {
	if isLoopbackBind("0.0.0.0:6060") {
		t.Fatalf("0.0.0.0 must not be treated as loopback")
	}
	if !isLoopbackBind("127.0.0.1:6060") || !isLoopbackBind("localhost:6060") {
		t.Fatalf("127.0.0.1 / localhost must be accepted as loopback")
	}
	if fn := startPprof("0.0.0.0:0", "test"); fn != nil {
		fn()
		t.Fatalf("expected non-loopback pprof bind to be refused")
	}

	closeFn := startPprof("127.0.0.1:16069", "test")
	if closeFn == nil {
		t.Fatalf("expected loopback pprof server to start")
	}
	defer closeFn()

	resp, err := http.Get("http://127.0.0.1:16069/debug/pprof/")
	if err != nil {
		t.Fatalf("GET /debug/pprof/: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pprof status = %d, want 200", resp.StatusCode)
	}
}
