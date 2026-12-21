package automation

import (
	"reflect"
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
