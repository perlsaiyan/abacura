package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

func TestPerfCommandQueueLuaAndMCPTool(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	ses := mgr.CreateSession("test", config.SessionConfig{MUD: "kallisti", CommandChar: "#"})

	// Register and trigger a Lua trigger to exercise Lua lock wait & trigger timing.
	if err := ses.Lua.LoadString("test_perf.lua", `
		on_action("^You hit", function(m)
			local x = 0
			for i = 1, 200 do x = x + i end
		end, { name = "hit_counter" })
	`); err != nil {
		t.Fatalf("LoadString: %v", err)
	}

	ses.Perf.RecordCommandSent(0, time.Now().Add(-20*time.Millisecond))
	ses.processIncomingLine("You hit a goblin.", "You hit a goblin.", false)

	// Enqueue and dispatch a task via TaskQueue to record queue wait stats.
	ses.Queue.Add(automation.Task{Cmd: "look", Queue: "nco", Priority: 10, Duration: 0})
	ses.Queue.Step(time.Now().Add(5 * time.Millisecond))

	// Run #perf command and verify output contains all sections.
	ses.HandleInput("#perf")
	scroll := ses.ScrollbackSnapshot()
	var combined strings.Builder
	for _, l := range scroll {
		combined.WriteString(l.Stripped + "\n")
	}
	out := combined.String()
	for _, want := range []string{"MUD Latency", "Task Queues", "Lua Runtime", "test_perf.lua:hit_counter", "TUI & Map"} {
		if !strings.Contains(out, want) {
			t.Fatalf("#perf output missing %q:\n%s", want, out)
		}
	}

	// Verify MCP/AI get_perf tool returns structured JSON snapshot.
	raw := mgr.AI.ExecuteTool(context.Background(), "test", "mcp", "get_perf", json.RawMessage(`{"session":"test"}`))
	var snap perf.PerfSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("get_perf JSON decode failed: %v (raw=%s)", err, raw)
	}
	if snap.Session.IdleRTT.Count != 1 {
		t.Fatalf("expected IdleRTT.Count=1, got %+v", snap.Session.IdleRTT)
	}
	if len(snap.Session.TopTriggers) == 0 || snap.Session.TopTriggers[0].Name != "test_perf.lua:hit_counter" {
		t.Fatalf("expected hit_counter in TopTriggers, got %+v", snap.Session.TopTriggers)
	}

	// Reset via #perf reset and confirm cleared.
	ses.HandleInput("#perf reset")
	if got := mgr.Perf.Snapshot("test").Session.IdleRTT.Count; got != 0 {
		t.Fatalf("expected IdleRTT.Count=0 after #perf reset, got %d", got)
	}
}
