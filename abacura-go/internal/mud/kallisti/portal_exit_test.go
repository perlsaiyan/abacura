package kallisti

import (
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

func TestAutoLearnAndPathfindPortalExit(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	// Seed Midgaard Temple [3001] -> Market Square [3014], and North Pole Ladder [800] -> Santa's House [807].
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "3001", Name: "The Temple Of Midgaard", AreaName: "Midgaard City",
		Exits: map[string]atlas.Exit{
			"south": {FromVnum: "3001", Direction: "south", ToVnum: "3014"},
		},
	})
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "3014", Name: "Market Square", AreaName: "Midgaard City",
		Exits: map[string]atlas.Exit{
			"north": {FromVnum: "3014", Direction: "north", ToVnum: "3001"},
		},
	})
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "800", Name: "On A Ladder", AreaName: "North Pole",
		Exits: map[string]atlas.Exit{
			"up": {FromVnum: "800", Direction: "up", ToVnum: "807"},
		},
	})
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "807", Name: "Santa's House", AreaName: "North Pole",
		Exits: map[string]atlas.Exit{
			"south": {FromVnum: "807", Direction: "south", ToVnum: "800"},
		},
	})

	a := New()
	a.ConfigureWorld(w)
	a.InitSession(&testSessionAPI{w: w})

	// Before walking through the portal, there is no path from [3001] to [807].
	if _, found := w.FindPath("3001", "807", atlas.PathOptions{}); found {
		t.Fatal("expected no path to [807] before portal is learned")
	}

	// Arrive in [3014], send `enter portal`, and arrive in [800].
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "3014", "name": "Market Square", "area": "Midgaard City",
		"exits": map[string]any{"north": "3001"},
	})
	a.OnCommandSent("enter portal")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "800", "name": "On A Ladder", "area": "North Pole",
		"exits": map[string]any{"up": "807"},
	})

	// Verify [3014] learned the custom portal exit.
	r3014, ok := w.GetRoom("3014")
	if !ok {
		t.Fatal("missing room 3014")
	}
	ex, exists := r3014.Exits["enter portal"]
	if !exists || ex.ToVnum != "800" || ex.Commands != "enter portal" {
		t.Fatalf("expected learned portal exit [3014]->[800] via 'enter portal', got %+v (exists=%v)", ex, exists)
	}

	// Revisiting [3014] via GMCP (which only reports cardinal exits) must preserve the portal exit.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "3014", "name": "Market Square", "area": "Midgaard City",
		"exits": map[string]any{"north": "3001"},
	})
	r3014, _ = w.GetRoom("3014")
	if _, stillThere := r3014.Exits["enter portal"]; !stillThere {
		t.Fatal("expected GMCP Room.Info revisit to preserve learned portal exit")
	}

	// Pathfinder should now route [3001] -> [807] seamlessly using `enter portal`.
	path, found := w.FindPath("3001", "807", atlas.PathOptions{})
	if !found || path == nil {
		t.Fatal("expected FindPath from [3001] to [807] via learned portal exit")
	}
	cmds := path.Commands()
	want := []string{"s", "enter portal", "u"}
	if len(cmds) != len(want) {
		t.Fatalf("got commands %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("cmd[%d] = %q, want %q (all=%v)", i, cmds[i], want[i], cmds)
		}
	}

	// If the seasonal portal later disappears, trying `enter portal` and getting "Enter what?" prunes it.
	a.OnCommandSent("enter portal")
	a.OnLine("Enter what?", "Enter what?")
	r3014, _ = w.GetRoom("3014")
	if _, stillThere := r3014.Exits["enter portal"]; stillThere {
		t.Fatal("expected stale portal exit to be pruned after 'Enter what?'")
	}
}

func TestNonPortalCommandsNotLearnedAsExits(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	w.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "5000", Name: "Desert", Exits: map[string]atlas.Exit{}})
	w.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3001", Name: "Temple", Exits: map[string]atlas.Exit{}})

	a := New()
	a.ConfigureWorld(w)
	a.InitSession(&testSessionAPI{w: w})

	a.OnGMCP("Room.Info", nil, map[string]any{"num": "5000", "name": "Desert", "exits": map[string]any{}})
	a.OnCommandSent("recite recall")
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "3001", "name": "Temple", "exits": map[string]any{}})

	r5000, _ := w.GetRoom("5000")
	if len(r5000.Exits) != 0 {
		t.Fatalf("expected recall not to be recorded as a room exit, got %+v", r5000.Exits)
	}
}
