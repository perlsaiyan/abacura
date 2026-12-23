package perf

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHistogramPercentilesAndReset(t *testing.T) {
	h := NewHistogram(100)
	for i := 1; i <= 100; i++ {
		h.Record(time.Duration(i) * time.Millisecond)
	}
	s := h.Summary()
	if s.Count != 100 {
		t.Fatalf("count = %d, want 100", s.Count)
	}
	if s.P50Ms != 50 {
		t.Fatalf("p50 = %.2f, want 50", s.P50Ms)
	}
	if s.P95Ms != 95 {
		t.Fatalf("p95 = %.2f, want 95", s.P95Ms)
	}
	if s.MaxMs != 100 {
		t.Fatalf("max = %.2f, want 100", s.MaxMs)
	}
	h.Reset()
	if got := h.Summary().Count; got != 0 {
		t.Fatalf("after reset count = %d, want 0", got)
	}
}

func TestCollectorIdleVsQueuedRTTQueuesAndLua(t *testing.T) {
	c := NewCollector()
	sm := c.Session("pif")

	t0 := time.Now()
	// Idle command (MUD Q == 0)
	sm.RecordCommandSent(0, t0)
	sm.RecordIncoming(true, t0.Add(35*time.Millisecond))

	// Queued command (MUD Q == 2)
	sm.RecordCommandSent(2, t0.Add(time.Second))
	sm.RecordIncoming(false, t0.Add(1500*time.Millisecond))

	// Queue wait & Lua metrics
	sm.RecordQueueDispatch("heal", 12*time.Millisecond)
	sm.RecordQueueDispatch("combat", 45*time.Millisecond)
	sm.RecordQueueFlush("combat", 3)
	sm.RecordQueueExpire(1)
	sm.RecordLuaLockWait(2 * time.Millisecond)
	sm.RecordLuaTrigger("autoheal.lua:low_hp", 4*time.Millisecond)
	sm.RecordLuaTicker("cata.lua:tick", 9*time.Millisecond)
	sm.RecordLuaEvent("gmcp.Room.Info@cata.lua", 3*time.Millisecond)

	c.TUI().RecordViewRender(1500 * time.Microsecond)
	c.TUI().RecordMapTileRender(11 * time.Millisecond)
	c.TUI().RecordMapTextRender(800 * time.Microsecond)

	snap := c.Snapshot("pif")
	if snap.Session.IdleRTT.Count != 1 || snap.Session.IdleRTT.P50Ms < 34 || snap.Session.IdleRTT.P50Ms > 36 {
		t.Fatalf("unexpected IdleRTT: %+v", snap.Session.IdleRTT)
	}
	if snap.Session.QueuedRTT.Count != 1 || snap.Session.QueuedRTT.P50Ms < 499 || snap.Session.QueuedRTT.P50Ms > 501 {
		t.Fatalf("unexpected QueuedRTT: %+v", snap.Session.QueuedRTT)
	}
	if snap.Session.MaxMudQueue != 2 {
		t.Fatalf("max mud queue = %d, want 2", snap.Session.MaxMudQueue)
	}
	if len(snap.Session.Queues) != 2 || snap.Session.QueueExpired != 1 {
		t.Fatalf("unexpected queues: %+v expired=%d", snap.Session.Queues, snap.Session.QueueExpired)
	}
	if len(snap.Session.TopTriggers) != 1 || snap.Session.TopTriggers[0].Name != "autoheal.lua:low_hp" {
		t.Fatalf("unexpected triggers: %+v", snap.Session.TopTriggers)
	}
	if snap.TUI.MapTileRender.Count != 1 {
		t.Fatalf("unexpected TUI map tile render: %+v", snap.TUI.MapTileRender)
	}

	report := c.FormatReport("pif", "")
	for _, want := range []string{"MUD Latency", "Idle RTT", "Queued RTT", "Task Queues", "Lua Runtime", "autoheal.lua:low_hp", "TUI & Map"} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
}

func TestCollectorConcurrentSafety(t *testing.T) {
	c := NewCollector()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sm := c.Session("pif")
			for i := 0; i < 100; i++ {
				now := time.Now()
				sm.RecordCommandSent(id%3, now)
				sm.RecordIncoming(i%2 == 0, now.Add(5*time.Millisecond))
				sm.RecordQueueDispatch("heal", time.Millisecond)
				sm.RecordLuaLockWait(100 * time.Microsecond)
				sm.RecordLuaTrigger("trig", 200*time.Microsecond)
				c.TUI().RecordViewRender(300 * time.Microsecond)
				if i%25 == 0 {
					_ = c.FormatReport("pif", "")
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestCollectorRemoteTUIPerfAndReset(t *testing.T) {
	c := NewCollector()
	if gen := c.TUIResetGen(); gen != 0 {
		t.Fatalf("initial TUIResetGen = %d, want 0", gen)
	}

	// Headless daemon has 0 local TUI renders; remote TUI snapshot should surface in Snapshot().
	remote := TUISnapshot{
		ViewRender:    HistSummary{Count: 42, AvgMs: 1.2, P50Ms: 0.9, P95Ms: 2.5, MaxMs: 4.0, LastMs: 1.0},
		MapTextRender: HistSummary{Count: 5, AvgMs: 0.4, P50Ms: 0.3, P95Ms: 0.8, MaxMs: 0.8, LastMs: 0.3},
	}
	c.SetRemoteTUI(remote)

	snap := c.Snapshot("pif")
	if snap.TUI.ViewRender.Count != 42 || snap.TUI.MapTextRender.Count != 5 {
		t.Fatalf("expected remote TUI snapshot in headless collector, got %+v", snap.TUI)
	}

	// Reset clears remote TUI and increments TUIResetGen so attached clients reset too.
	c.Reset("pif")
	if gen := c.TUIResetGen(); gen != 1 {
		t.Fatalf("post-reset TUIResetGen = %d, want 1", gen)
	}
	snap = c.Snapshot("pif")
	if snap.TUI.ViewRender.Count != 0 {
		t.Fatalf("expected cleared TUI count after reset, got %+v", snap.TUI)
	}
}
