package automation

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestTriggerPriorityAndGag(t *testing.T) {
	tm := NewTriggerManager()
	var order []string

	_, err := tm.Add(&Trigger{
		Name:     "low",
		Pattern:  `^A goblin hits you for (\d+) damage\.`,
		Priority: 20,
		Callback: func(ctx *LineContext, m []string) {
			order = append(order, "low:"+m[1])
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = tm.Add(&Trigger{
		Name:     "high",
		Pattern:  `hits you for (\d+)`,
		Priority: 5,
		Callback: func(ctx *LineContext, m []string) {
			order = append(order, "high:"+m[1])
			ctx.Gag = true
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := &LineContext{
		Raw:      "A goblin hits you for 42 damage.",
		Stripped: "A goblin hits you for 42 damage.",
	}
	n := tm.Process(ctx)
	if n != 2 || !ctx.Gag {
		t.Fatalf("expected 2 matches + gag, got n=%d gag=%v", n, ctx.Gag)
	}
	want := []string{"high:42", "low:42"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestSplitInputAndSpeedwalk(t *testing.T) {
	parts := SplitInput(`say hello\;world;3n2e;look`)
	want := []string{"say hello;world", "3n2e", "look"}
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("SplitInput = %#v, want %#v", parts, want)
	}

	steps, ok := ExpandSpeedwalk("3n2eu")
	wantSteps := []string{"n", "n", "n", "e", "e", "u"}
	if !ok || !reflect.DeepEqual(steps, wantSteps) {
		t.Fatalf("ExpandSpeedwalk = %v (%v), want %v", steps, ok, wantSteps)
	}
}

func TestTaskQueuePriorityChainAndFlushByTag(t *testing.T) {
	var executed []string
	tq := NewTaskQueue(func(cmd, tag string) {
		executed = append(executed, tag+":"+cmd)
	}, nil)

	inCombat := false
	tq.SetQueues(map[string]QueuePolicy{
		"heal": {Priority: 10},
		"nco":  {Priority: 40, InsertCheck: func() bool { return !inCombat }},
	})

	tq.Add(Task{Cmd: "loot corpse", Queue: "nco", Duration: 0, Tag: "lua"})
	tq.Add(Task{Cmd: "cast heal", Queue: "heal", Duration: 0, Tag: "ai"})
	tq.AddChain(
		Task{Cmd: "open chest", Queue: "nco", Duration: 0, Tag: "user"},
		Task{Cmd: "get gold chest", Queue: "nco", Duration: 0, Tag: "user"},
	)

	// Flush AI tasks before stepping.
	if dropped := tq.FlushByTag("ai"); dropped != 1 {
		t.Fatalf("expected 1 AI task flushed, got %d", dropped)
	}

	tq.Step(time.Now())
	want := []string{"lua:loot corpse", "user:open chest", "user:get gold chest"}
	if !reflect.DeepEqual(executed, want) {
		t.Fatalf("executed = %v, want %v", executed, want)
	}
}

func TestTaskQueueServerQueueGateAndRemoveByCmd(t *testing.T) {
	var executed []string
	tq := NewTaskQueue(func(cmd, tag string) {
		executed = append(executed, cmd)
	}, nil)

	srvQ := 2
	tq.SetServerQueueFunc(func() int { return srvQ })

	tq.Add(Task{Cmd: "icestorm", Queue: "combat", MaxServerQueue: 1, Duration: 0})
	tq.Add(Task{Cmd: "valmeyjar", Queue: "NCO", Duration: 0})
	tq.RemoveByCmd("VALMEYJAR")

	// Server queue is 2 >= 1, so icestorm must wait.
	tq.Step(time.Now())
	if len(executed) != 0 {
		t.Fatalf("expected 0 executed while server queue >= 1, got %v", executed)
	}

	// Drain server queue to 0: icestorm should execute now, valmeyjar was removed.
	srvQ = 0
	tq.Step(time.Now())
	if !reflect.DeepEqual(executed, []string{"icestorm"}) {
		t.Fatalf("executed = %v, want [icestorm]", executed)
	}
}

func TestTriggerManagerConcurrentAddRemoveProcess(t *testing.T) {
	tm := NewTriggerManager()
	for i := 0; i < 20; i++ {
		_, err := tm.Add(&Trigger{
			Name:     fmt.Sprintf("seed-%d", i),
			Source:   "base.lua",
			Pattern:  fmt.Sprintf(`^Seed line %d (\d+)`, i),
			Priority: i,
			Callback: func(ctx *LineContext, m []string) {},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	// Concurrent readers calling Process() continuously (lock-free COW path).
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				ctx := &LineContext{
					Raw:      "Seed line 5 12345",
					Stripped: "Seed line 5 12345",
				}
				_ = tm.Process(ctx)
			}
		}()
	}
	// Concurrent writer hot-reloading triggers by source.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = tm.Add(&Trigger{
				Name:     fmt.Sprintf("dyn-%d", i%5),
				Source:   "reload.lua",
				Pattern:  `^Dynamic line (\d+)`,
				Priority: 10,
				Callback: func(ctx *LineContext, m []string) {},
			})
			if i%10 == 0 {
				tm.RemoveBySource("reload.lua")
			}
		}
	}()
	wg.Wait()
}

func BenchmarkTriggerManagerProcess(b *testing.B) {
	tm := NewTriggerManager()
	for i := 0; i < 50; i++ {
		_, err := tm.Add(&Trigger{
			Name:     fmt.Sprintf("trg-%d", i),
			Pattern:  fmt.Sprintf(`^Unique prefix %d matches (\d+)`, i),
			Priority: i,
			Callback: func(ctx *LineContext, m []string) {},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	ctx := &LineContext{
		Raw:      "You critically vaporize a huskarl with your sting. (244 damage)",
		Stripped: "You critically vaporize a huskarl with your sting. (244 damage)",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tm.Process(ctx)
	}
}

func TestTaskQueueWaitForChainBarrier(t *testing.T) {
	var executed []string
	tq := NewTaskQueue(func(cmd, tag string) {
		executed = append(executed, cmd)
	}, nil)

	// Classic instant-vs-queued pair: `look` must NOT fire until `sac corpse` has been
	// sent AND the MUD replies with "You sacrifice the corpse to the gods."
	tq.AddChain(
		Task{Cmd: "extract corpse", Queue: "nco", Duration: 0},
		Task{Cmd: "get corpse", Queue: "nco", Duration: 0},
		Task{Cmd: "sac corpse", Queue: "nco", Duration: 0},
		Task{Cmd: "look", Queue: "nco", Duration: 0, WaitFor: `^You sacrifice the corpse to the gods\.`, Timeout: 5 * time.Second},
	)

	// A matching line BEFORE `sac corpse` is even sent must NOT prematurely unlock `look`!
	if n := tq.NotifyLine("You sacrifice the corpse to the gods."); n != 0 {
		t.Fatalf("expected 0 unlocked before WaitPrior inserted, got %d", n)
	}

	// Step dispatches extract/get/sac, but holds `look` behind the wait_for barrier.
	tq.Step(time.Now())
	wantBefore := []string{"extract corpse", "get corpse", "sac corpse"}
	if !reflect.DeepEqual(executed, wantBefore) {
		t.Fatalf("executed before match = %v, want %v", executed, wantBefore)
	}

	// Non-matching lines keep `look` held.
	if n := tq.NotifyLine("You extract some divine bone from a huskarl."); n != 0 {
		t.Fatalf("unexpected unlock on non-matching line: %d", n)
	}
	tq.Step(time.Now())
	if len(executed) != 3 {
		t.Fatalf("look dispatched prematurely: %v", executed)
	}

	// Matching confirmation unlocks `look` immediately!
	if n := tq.NotifyLine("You sacrifice the corpse to the gods."); n != 1 {
		t.Fatalf("expected 1 unlocked on matching line, got %d", n)
	}
	tq.Step(time.Now())
	wantAfter := []string{"extract corpse", "get corpse", "sac corpse", "look"}
	if !reflect.DeepEqual(executed, wantAfter) {
		t.Fatalf("executed after match = %v, want %v", executed, wantAfter)
	}
	// Fast-path flag must clear back to false once no wait_for tasks remain.
	if tq.hasWaitFor.Load() {
		t.Fatalf("expected hasWaitFor=false after all wait_for tasks dispatched")
	}
}
