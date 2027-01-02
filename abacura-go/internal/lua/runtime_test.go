package lua

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
)

type fakeHost struct {
	mu       sync.Mutex
	triggers *automation.TriggerManager
	aliases  *automation.AliasManager
	commands *automation.CommandRegistry
	tickers  *automation.TickerManager
	queue    *automation.TaskQueue
	world    *atlas.World
	bestiary *bestiary.Registry
	sent     []string
	outputs  []string
	kv       map[string]string
	onInput  func(line string)
}

func newFakeHost() *fakeHost {
	w := atlas.NewWorld("test", nil)
	w.UpsertRoom(atlas.Room{Vnum: "100", Name: "Start", Exits: map[string]atlas.Exit{"north": {FromVnum: "100", Direction: "north", ToVnum: "101"}}})
	w.UpsertRoom(atlas.Room{Vnum: "101", Name: "Goal", Exits: map[string]atlas.Exit{"south": {FromVnum: "101", Direction: "south", ToVnum: "100"}}})
	f := &fakeHost{
		triggers: automation.NewTriggerManager(),
		aliases:  automation.NewAliasManager(),
		commands: automation.NewCommandRegistry(),
		tickers:  automation.NewTickerManager(),
		world:    w,
		bestiary: bestiary.NewRegistry("test", nil),
		kv:       make(map[string]string),
	}
	f.queue = automation.NewTaskQueue(func(cmd, tag string) {
		f.SendRawCommand(cmd)
	}, nil)
	return f
}

func (f *fakeHost) SessionName() string                                    { return "test" }
func (f *fakeHost) IsConnected() bool                                      { return true }
func (f *fakeHost) SendRawCommand(cmd string) {
	f.mu.Lock()
	f.sent = append(f.sent, cmd)
	f.mu.Unlock()
}
func (f *fakeHost) HandleInput(line string) {
	f.mu.Lock()
	cb := f.onInput
	f.sent = append(f.sent, "in:"+line)
	f.mu.Unlock()
	if cb != nil {
		cb(line)
	}
}
func (f *fakeHost) OutputClient(text string)                               { f.outputs = append(f.outputs, text) }
func (f *fakeHost) AddTrigger(t *automation.Trigger) (string, error)       { return f.triggers.Add(t) }
func (f *fakeHost) RemoveTriggersBySource(source string) int               { return f.triggers.RemoveBySource(source) }
func (f *fakeHost) SetAlias(a *automation.Alias)                           { f.aliases.Set(a) }
func (f *fakeHost) RemoveAliasesBySource(source string) int                { return f.aliases.RemoveBySource(source) }
func (f *fakeHost) RegisterCommand(c *automation.Command)                  { f.commands.Register(c) }
func (f *fakeHost) RemoveCommandsBySource(source string) int               { return f.commands.RemoveBySource(source) }
func (f *fakeHost) AddTicker(t *automation.Ticker) string                  { return f.tickers.Add(t) }
func (f *fakeHost) RemoveTickersBySource(source string) int                { return f.tickers.RemoveBySource(source) }
func (f *fakeHost) SubscribeEvent(eventType, source string, fn func(any))  {}
func (f *fakeHost) UnsubscribeEventsBySource(source string) int            { return 0 }
func (f *fakeHost) EnqueueTask(t automation.Task) uint64           { return f.queue.Add(t) }
func (f *fakeHost) EnqueueChain(tasks ...automation.Task) []uint64 { return f.queue.AddChain(tasks...) }
func (f *fakeHost) FlushQueue(q string) int                        { return f.queue.Flush(q) }
func (f *fakeHost) RemoveQueuedCmd(cmd string) int                 { return f.queue.RemoveByCmd(cmd) }
func (f *fakeHost) QueueLen(queueName string) int {
	tasks := f.queue.Snapshot().Tasks
	if queueName == "" {
		return len(tasks)
	}
	n := 0
	for _, t := range tasks {
		if queueName == "active" {
			if t.Queue != "nco" && t.Queue != "move" {
				n++
			}
		} else if t.Queue == queueName {
			n++
		}
	}
	return n
}
func (f *fakeHost) GMCPValue(pkg string) (any, bool)                       { return nil, false }
func (f *fakeHost) GMCPItems(location string) []map[string]any             { return nil }
func (f *fakeHost) SendGMCP(pkg string, payload any) error                 { return nil }
func (f *fakeHost) MSDPValue(variable string) (any, bool)                  { return nil, false }
func (f *fakeHost) ListSessions() []string                                 { return []string{"test"} }
func (f *fakeHost) SendToSession(sessionName, line string) error           { return nil }
func (f *fakeHost) GetKV(key string) (string, bool, error) { v, ok := f.kv[key]; return v, ok, nil }
func (f *fakeHost) SetKV(key, val string) error            { f.kv[key] = val; return nil }
func (f *fakeHost) GetScopedKV(scope, key string) (string, bool, error) {
	v, ok := f.kv[scope+":"+key]
	return v, ok, nil
}
func (f *fakeHost) SetScopedKV(scope, key, val string) error {
	f.kv[scope+":"+key] = val
	return nil
}
func (f *fakeHost) World() *atlas.World          { return f.world }
func (f *fakeHost) Bestiary() *bestiary.Registry { return f.bestiary }
func (f *fakeHost) CurrentRoomContext() string { return "100" }
func (f *fakeHost) CharName() string           { return "Krug" }
func (f *fakeHost) CharLevel() int             { return 50 }
func (f *fakeHost) SetCustomPanel(id, side, title string, lines []string, order int, source string) {
	f.mu.Lock()
	if f.kv == nil {
		f.kv = make(map[string]string)
	}
	f.kv["panel:"+id] = side + "|" + title + "|" + strings.Join(lines, ";")
	f.mu.Unlock()
}
func (f *fakeHost) ClearCustomPanel(id string) {
	f.mu.Lock()
	delete(f.kv, "panel:"+id)
	f.mu.Unlock()
}
func (f *fakeHost) ClearCustomPanelsBySource(source string) int { return 0 }

func TestLuaSandboxREPLAndHotReload(t *testing.T) {
	h := newFakeHost()
	rt := NewRuntime(h)
	rt.callTimeout = 150 * time.Millisecond
	defer rt.Close()

	// Verify sandbox blocks os/io.
	if _, err := rt.Eval(`os.execute("echo hi")`); err == nil {
		t.Fatalf("expected sandbox to block os.execute")
	}

	// Verify infinite loop hits timeout cleanly instead of hanging.
	if _, err := rt.Eval(`while true do end`); err == nil {
		t.Fatalf("expected timeout error on infinite loop")
	}

	// Verify REPL expression evaluation.
	res, err := rt.Eval(`2 + 40`)
	if err != nil || res != "42" {
		t.Fatalf("Eval(2+40) = (%q, %v), want (42, nil)", res, err)
	}

	// Verify character-scoped and global KV state helpers.
	if _, err := rt.Eval(`state.char_set("craft", "bone"); state.global_set("acct", "bhang")`); err != nil {
		t.Fatalf("state.char_set/global_set: %v", err)
	}
	if res, err := rt.Eval(`state.char_get("craft") .. ":" .. state.global_get("acct")`); err != nil || res != "bone:bhang" {
		t.Fatalf("scoped KV = (%q, %v), want bone:bhang", res, err)
	}

	// Verify file load + hot-reload cleans up previous triggers cleanly without duplicates.
	scriptPath := filepath.Join(t.TempDir(), "auto.lua")
	script1 := `on_action("^hello (.+)", function(m) send("wave " .. m[1]) end)`
	if err := os.WriteFile(scriptPath, []byte(script1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rt.LoadFile(scriptPath); err != nil {
		t.Fatal(err)
	}
	if len(h.triggers.List()) != 1 {
		t.Fatalf("expected 1 trigger after initial load, got %d", len(h.triggers.List()))
	}

	script2 := `on_action("^hello (.+)", function(m) send("bow " .. m[1]) end)`
	if err := os.WriteFile(scriptPath, []byte(script2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rt.LoadFile(scriptPath); err != nil {
		t.Fatal(err)
	}
	if len(h.triggers.List()) != 1 {
		t.Fatalf("expected 1 trigger after hot-reload (old cleaned up), got %d", len(h.triggers.List()))
	}

	h.triggers.Process(&automation.LineContext{Raw: "hello alice", Stripped: "hello alice"})
	if len(h.sent) != 1 || !strings.Contains(h.sent[0], "bow alice") {
		t.Fatalf("expected updated trigger to send 'bow alice', got %v", h.sent)
	}

	// Verify atlas Lua bindings (room_count, room, find_path).
	if cnt, err := rt.Eval(`atlas.room_count()`); err != nil || cnt != "2" {
		t.Fatalf("atlas.room_count() = (%q, %v), want (2, nil)", cnt, err)
	}
	if p, err := rt.Eval(`atlas.find_path("101").simplified`); err != nil || p != "n" {
		t.Fatalf("atlas.find_path('101').simplified = (%q, %v), want ('n', nil)", p, err)
	}
	// Verify clock() and json.encode / json.decode roundtrip.
	if res, err := rt.Eval(`json.decode(json.encode({buffs={"bless","barkskin"}, on=true})).buffs[2]`); err != nil || res != "barkskin" {
		t.Fatalf("json roundtrip = (%q, %v), want ('barkskin', nil)", res, err)
	}
	if res, err := rt.Eval(`clock() >= 0`); err != nil || res != "true" {
		t.Fatalf("clock() >= 0 = (%q, %v), want ('true', nil)", res, err)
	}
	if res, err := rt.Eval(`unix_time() > 1700000000`); err != nil || res != "true" {
		t.Fatalf("unix_time() > 1700000000 = (%q, %v), want ('true', nil)", res, err)
	}
}

func TestInputReentrantNoDeadlock(t *testing.T) {
	h := newFakeHost()
	defer h.world.Close()

	rt := NewRuntime(h)
	defer rt.Close()

	done := make(chan struct{})
	h.onInput = func(line string) {
		if strings.HasPrefix(line, "#") {
			_, _ = h.commands.Execute(line[1:])
		}
	}

	if _, err := rt.Eval(`
		on_command("cmd_a", function()
			input("#cmd_b hello")
		end)
		on_command("cmd_b", function(arg)
			send("got:" .. arg)
		end)
	`); err != nil {
		t.Fatalf("eval: %v", err)
	}

	go func() {
		_, _ = h.commands.Execute("cmd_a")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock detected when Lua command called input() re-entrantly!")
	}

	// Wait briefly for async FIFO inputLoop to dispatch cmd_b
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		found := false
		for _, s := range h.sent {
			if s == "got:hello" {
				found = true
				break
			}
		}
		h.mu.Unlock()
		if found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected re-entrant cmd_b to execute and send 'got:hello', sent=%v", h.sent)
}

func TestLuaUIPanelAPI(t *testing.T) {
	h := newFakeHost()
	rt := NewRuntime(h)
	defer rt.Close()

	if _, err := rt.Eval(`
		ui.panel("craft", "Crafting", {"Mode: carve", "Left: 42 · ETA 13m"}, { side = "right", order = 10 })
	`); err != nil {
		t.Fatalf("eval ui.panel: %v", err)
	}
	h.mu.Lock()
	got := h.kv["panel:craft"]
	h.mu.Unlock()
	if got != "right|Crafting|Mode: carve;Left: 42 · ETA 13m" {
		t.Fatalf("unexpected panel payload: %q", got)
	}

	if _, err := rt.Eval(`ui.clear_panel("craft")`); err != nil {
		t.Fatalf("eval ui.clear_panel: %v", err)
	}
	h.mu.Lock()
	_, stillThere := h.kv["panel:craft"]
	h.mu.Unlock()
	if stillThere {
		t.Fatalf("expected panel:craft to be cleared")
	}
}

func TestLuaQueueAddTimeoutAndChainTimeout(t *testing.T) {
	h := newFakeHost()
	rt := NewRuntime(h)
	defer rt.Close()

	if _, err := rt.Eval(`
		queue.add("heal pif", { q = "heal", priority = 1, dur = 0.65, timeout = 3.0, max_queue = 2 })
		queue.add_chain({
			{ cmd = "refresh bif", q = "combat", priority = 2, timeout = 2.5 },
			{ cmd = "look", q = "nco", timeout = 4.0 },
		})
	`); err != nil {
		t.Fatalf("eval queue timeout: %v", err)
	}

	snap := h.queue.Snapshot()
	if len(snap.Tasks) != 3 {
		t.Fatalf("expected 3 queued tasks, got %d", len(snap.Tasks))
	}
	want := map[string]time.Duration{
		"heal pif":    3 * time.Second,
		"refresh bif": 2500 * time.Millisecond,
		"look":        4 * time.Second,
	}
	for _, tk := range snap.Tasks {
		if tk.Timeout != want[tk.Cmd] {
			t.Fatalf("task %q Timeout = %v, want %v", tk.Cmd, tk.Timeout, want[tk.Cmd])
		}
	}

	// Stepping past all timeouts expires every task instead of executing stale commands.
	h.queue.Step(time.Now().Add(5 * time.Second))
	if got := len(h.queue.Snapshot().Tasks); got != 0 {
		t.Fatalf("expected all timed-out tasks to expire, %d remain", got)
	}
	h.mu.Lock()
	sentCount := len(h.sent)
	h.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("expected 0 stale commands dispatched after timeout, got %v", h.sent)
	}
}

func TestLuaQueueWaitForOptionAndValidation(t *testing.T) {
	h := newFakeHost()
	rt := NewRuntime(h)
	defer rt.Close()

	if _, err := rt.Eval(`
		queue.add_chain({
			{ cmd = "sac corpse", q = "nco", dur = 0 },
			{ cmd = "look", q = "nco", dur = 0, wait_for = "^You sacrifice the corpse", timeout = 8.0 },
		})
	`); err != nil {
		t.Fatalf("eval wait_for chain: %v", err)
	}

	h.queue.Step(time.Now())
	h.mu.Lock()
	gotBefore := append([]string(nil), h.sent...)
	h.mu.Unlock()
	if len(gotBefore) != 1 || gotBefore[0] != "sac corpse" {
		t.Fatalf("expected only [sac corpse] before match, got %v", gotBefore)
	}

	h.queue.NotifyLine("You sacrifice the corpse to the gods.")
	h.queue.Step(time.Now())
	h.mu.Lock()
	gotAfter := append([]string(nil), h.sent...)
	h.mu.Unlock()
	if len(gotAfter) != 2 || gotAfter[1] != "look" {
		t.Fatalf("expected [sac corpse, look] after match, got %v", gotAfter)
	}

	// Invalid regex must raise a Lua error rather than silently hanging forever.
	if _, err := rt.Eval(`queue.add("look", { wait_for = "[unclosed" })`); err == nil {
		t.Fatalf("expected invalid wait_for regex to error in Lua")
	}
}

func TestLuaSymlinkHotReloadIncludingUnderscoreScript(t *testing.T) {
	realDir := filepath.Join(t.TempDir(), "real-scripts")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "scripts-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	realFile := filepath.Join(realDir, "_pif_test.lua")
	linkFile := filepath.Join(linkDir, "_pif_test.lua")
	if err := os.WriteFile(realFile, []byte(`_G.ver = 1`), 0o644); err != nil {
		t.Fatal(err)
	}

	h := newFakeHost()
	rt := NewRuntime(h)
	defer rt.Close()

	// Load via the symlink path, then watch via the symlink directory.
	if err := rt.LoadFile(linkFile); err != nil {
		t.Fatalf("LoadFile via symlink: %v", err)
	}
	reloaded := make(chan string, 4)
	if err := rt.WatchDirs([]string{linkDir}, func(path string, err error) {
		if err == nil {
			reloaded <- path
		}
	}); err != nil {
		t.Fatalf("WatchDirs: %v", err)
	}

	// Edit the underlying real repo file directly (matching editing ~/git/abacura-scripts).
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(realFile, []byte(`_G.ver = 2`), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case <-reloaded:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for symlinked underscore script hot-reload")
	}

	got, err := rt.Eval(`return tostring(_G.ver)`)
	if err != nil || got != "2" {
		t.Fatalf("expected hot-reloaded _G.ver == 2, got %q (err=%v)", got, err)
	}
}

func TestLuaMobRegistryAPI(t *testing.T) {
	host := newFakeHost()
	rt := NewRuntime(host)
	defer rt.Close()

	_, err := rt.Eval(`
		mob.observe("A wall of flames", {
			room = "13042",
			area = "High Tower of Sorcery",
			keyword = "elemental",
			tags = { "blocker", "aggro" },
			kill = true,
			meta = { align = "neutral", harvest = { mat = "ash" } },
			room_meta = { blocks_dir = "e" },
		})
		mob.observe("wall of flames", {
			room = "13042",
			kill = 2,
			remove_tags = { "aggro" },
			meta = { avg_xp = 42000, harvest = { qual = "good" } },
		})
	`)
	if err != nil {
		t.Fatalf("Eval mob.observe failed: %v", err)
	}

	if got, err := rt.Eval(`return mob.keyword("the wall of flames")`); err != nil || got != "elemental" {
		t.Fatalf("mob.keyword = (%q, %v), want 'elemental'", got, err)
	}
	if got, err := rt.Eval(`
		local m = mob.get("a wall of flames")
		return tostring(m.kills) .. "|" .. tostring(m.meta.avg_xp) .. "|" .. m.meta.harvest.mat .. "|" .. m.meta.harvest.qual .. "|" .. m.rooms["13042"].meta.blocks_dir
	`); err != nil || got != "3|42000|ash|good|e" {
		t.Fatalf("mob.get mismatch = (%q, %v), want '3|42000|ash|good|e'", got, err)
	}
	if got, err := rt.Eval(`return tostring(#mob.in_room("13042")) .. "|" .. tostring(#mob.in_area("High Tower")) .. "|" .. tostring(#mob.search("", { tag = "blocker" }))`); err != nil || got != "1|1|1" {
		t.Fatalf("mob queries = (%q, %v), want '1|1|1'", got, err)
	}
	if got, err := rt.Eval(`mob.set_keyword("The spirit paladin", "paladin"); return mob.keyword("spirit paladin") .. "|" .. tostring(mob.count())`); err != nil || got != "paladin|2" {
		t.Fatalf("mob.set_keyword = (%q, %v), want 'paladin|2'", got, err)
	}
}
