package kallisti

import (
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

func TestVirtualMapper_CatalauniaFlowScanAndRelocalize(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// 1. Arrive at the fixed Catalaunia anchor: Emerging from the Strange Glade -> v:catalaunia:0,-1
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "?",
		"name":    "Emerging from the Strange Glade",
		"area":    "Unknown",
		"terrain": "Field",
		"exits":   map[string]any{"north": "?", "south": "?"},
	})
	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:0,-1" {
		t.Fatalf("anchor vnum = %q, want v:catalaunia:0,-1", got)
	}
	if got := a.Snapshot().AreaName; got != "Catalaunia" {
		t.Fatalf("anchor area = %q, want Catalaunia", got)
	}

	// 2. Step north into Along the River -> v:catalaunia:0,0 (GMCP arrives right before "You ride north.")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "?",
		"name":    "Along the River",
		"area":    "Unknown",
		"terrain": "Field",
		"exits":   map[string]any{"north": "?", "east": "?", "south": "?", "west": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	for _, line := range []string{
		"",
		"      ...",
		"     ..@..",
		"      ..(",
		"",
		"Along the River                                         1am |    N",
	} {
		a.OnLine(line, line)
	}
	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:0,0" {
		t.Fatalf("river vnum = %q, want v:catalaunia:0,0", got)
	}

	// Verify bidirectional link between anchor and river room
	anchor, ok := w.GetRoom("v:catalaunia:0,-1")
	if !ok || anchor.Exits["north"].ToVnum != "v:catalaunia:0,0" {
		t.Fatalf("expected anchor north -> v:catalaunia:0,0, got %+v", anchor.Exits)
	}
	river, ok := w.GetRoom("v:catalaunia:0,0")
	if !ok || river.Exits["south"].ToVnum != "v:catalaunia:0,-1" {
		t.Fatalf("expected river south -> v:catalaunia:0,-1, got %+v", river.Exits)
	}

	// 3. Step east into Fields -> v:catalaunia:1,0 and scan an adjacent War Room to the north & east
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "?",
		"name":    "On the Catalaunian Fields",
		"area":    "Unknown",
		"terrain": "Field",
		"exits":   map[string]any{"north": "?", "east": "?", "west": "?"},
	})
	a.OnLine("You ride east.", "You ride east.")
	fieldMM := []string{
		"       o........",
		"      ........@..",
		"       ..........",
		"             ...",
		"",
		"On the Catalaunian Fields                              12pm |    N",
	}
	for _, line := range fieldMM {
		a.OnLine(line, line)
	}
	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:1,0" {
		t.Fatalf("field vnum = %q, want v:catalaunia:1,0", got)
	}

	// Scan reveals two War Rooms adjacent to (1,0)
	a.OnLine("North - The Ostrogoth War Room", "North - The Ostrogoth War Room")
	a.OnLine("East  - War Room of Ardaric the Goth", "East  - War Room of Ardaric the Goth")

	warN, ok := w.GetRoom("v:catalaunia:1,1")
	if !ok || warN.Name != "The Ostrogoth War Room" || warN.Terrain != "Inside" {
		t.Fatalf("expected scanned Ostrogoth War Room at v:catalaunia:1,1 (Inside), got ok=%v room=%+v", ok, warN)
	}
	warE, ok := w.GetRoom("v:catalaunia:2,0")
	if !ok || warE.Name != "War Room of Ardaric the Goth" || warE.Terrain != "Inside" {
		t.Fatalf("expected scanned Ardaric War Room at v:catalaunia:2,0 (Inside), got ok=%v room=%+v", ok, warE)
	}

	// 4. Verify Atlas pathfinding & Kitty/Sixel graphical tile rendering work natively on virtual vnums!
	path, found := w.FindPath("v:catalaunia:0,-1", "v:catalaunia:2,0", atlas.PathOptions{})
	if !found || len(path.Commands()) != 3 {
		t.Fatalf("FindPath across virtual rooms failed: found=%v path=%+v", found, path)
	}
	img := w.RenderTileImage("v:catalaunia:1,0", 24, 16, 16)
	if img == nil || img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		t.Fatalf("RenderTileImage on virtual vnum returned invalid image: %v", img)
	}

	// 5. Simulate fresh client restart mid-Catalaunia (new Adapter sharing same World):
	// Sending `look` with the exact same ASCII minimap must auto-localize to v:catalaunia:1,0!
	a2 := New()
	a2.InitSession(&testSessionAPI{w: w})
	a2.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "?",
		"name":    "On the Catalaunian Fields",
		"area":    "Unknown",
		"terrain": "Field",
		"exits":   map[string]any{"north": "?", "east": "?", "west": "?"},
	})
	for _, line := range fieldMM {
		a2.OnLine(line, line)
	}
	if got := a2.Snapshot().RoomVnum; got != "v:catalaunia:1,0" {
		t.Fatalf("auto-localization after restart = %q, want v:catalaunia:1,0", got)
	}

	// 6. Leaving the "?" zone via recall to Midgaard Temple [3001] cleanly exits virtual mode
	a2.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "3001",
		"name":    "The Temple Of Midgaard",
		"area":    "Midgaard City",
		"terrain": "Inside",
		"exits":   map[string]any{"south": "3005"},
	})
	if got := a2.Snapshot().RoomVnum; got != "3001" {
		t.Fatalf("after recall vnum = %q, want 3001", got)
	}
	if a2.vmap.inUnknown {
		t.Fatalf("expected vmap.inUnknown=false after real room")
	}
}

func TestVirtualMapper_FixedAnchorMoveDoesNotDoubleAdvanceOrPoisonNoMagic(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	// Seed a stale poisoned NoMagic flag on v:catalaunia:0,0 to verify self-healing too.
	w.UpsertRoom(atlas.Room{
		MUD:     "kallisti",
		Vnum:    "v:catalaunia:0,0",
		Name:    "Along the River",
		NoMagic: true,
		Exits:   make(map[string]atlas.Exit),
	})

	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// 1. Start in Strange Glade (entered from a real room).
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "22465", "name": "Glade Edge", "area": "Wild", "terrain": "Forest"})
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Lost in a Strange Glade", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "south": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	if got := a.Snapshot().RoomVnum; got != "v:glade:0,0" {
		t.Fatalf("glade vnum = %q, want v:glade:0,0", got)
	}

	// 2. Step north into Emerging from the Strange Glade: GMCP arrives BEFORE "You ride north.",
	// followed by its [ NoMagic ] room header and prompt.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Emerging from the Strange Glade", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "south": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	a.OnLine("\x1b[1;35mEmerging from the Strange Glade                     7am |    N", "Emerging from the Strange Glade                     7am |    N")
	a.OnLine("\x1b[1;32mField                                            cloudy | W -+- E", "Field                                            cloudy | W -+- E")
	a.OnLine("\x1b[0m[ \x1b[1;34mNoMagic \x1b[0m]                                             |    S", "[ NoMagic ]                                             |    S")
	a.OnPrompt("< Pif | 9618h 10226m > ", "< Pif | 9618h 10226m > ")

	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:0,-1" {
		t.Fatalf("after entering anchor with move line: vnum = %q, want v:catalaunia:0,-1", got)
	}
	anchor, ok := w.GetRoom("v:catalaunia:0,-1")
	if !ok || !anchor.NoMagic {
		t.Fatalf("expected v:catalaunia:0,-1 to have NoMagic=true, got ok=%v room=%+v", ok, anchor)
	}
	glade, ok := w.GetRoom("v:glade:0,0")
	if !ok || glade.Exits["north"].ToVnum != "v:catalaunia:0,-1" {
		t.Fatalf("expected v:glade:0,0 north -> v:catalaunia:0,-1, got %+v", glade.Exits)
	}

	// 3. Now step north from Emerging from the Strange Glade into Along the River (NO NoMagic header).
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Along the River", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "east": "?", "west": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	a.OnLine("\x1b[1;35mAlong the River                                     8am |    N", "Along the River                                     8am |    N")
	a.OnLine("\x1b[1;32mField                                           raining | W -+- E", "Field                                           raining | W -+- E")
	a.OnLine("                                                        |        ", "                                                        |        ")
	a.OnPrompt("< Pif | 9618h 10226m > ", "< Pif | 9618h 10226m > ")

	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:0,0" {
		t.Fatalf("after stepping north to river: vnum = %q, want v:catalaunia:0,0", got)
	}
	river, ok := w.GetRoom("v:catalaunia:0,0")
	if !ok || river.NoMagic {
		t.Fatalf("expected stale NoMagic on v:catalaunia:0,0 to be cleared by live header, got ok=%v no_magic=%v", ok, river.NoMagic)
	}
}

func TestVirtualMapper_IdenticalInteriorMinimapDoesNotWarpOrMislocalize(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// 1. Anchor cleanly at Emerging from the Strange Glade -> v:catalaunia:0,-1, then north to 0,0.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Emerging from the Strange Glade", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "south": "?"},
	})
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Along the River", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "east": "?", "west": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	if got := a.Snapshot().RoomVnum; got != "v:catalaunia:0,0" {
		t.Fatalf("start vnum = %q, want v:catalaunia:0,0", got)
	}

	// 2. Walk east across three interior field rooms that all have the EXACT SAME all-dots minimap.
	identicalMM := []string{
		"      .............",
		"      .............",
		"      ......@......",
		"      .............",
		"      .............",
		"",
		"On the Catalaunian Fields                              12pm |    N",
	}
	for step, wantVnum := range []string{"v:catalaunia:1,0", "v:catalaunia:2,0", "v:catalaunia:3,0"} {
		a.OnGMCP("Room.Info", nil, map[string]any{
			"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field",
			"exits": map[string]any{"north": "?", "east": "?", "south": "?", "west": "?"},
		})
		a.OnLine("You ride east.", "You ride east.")
		for _, line := range identicalMM {
			a.OnLine(line, line)
		}
		if got := a.Snapshot().RoomVnum; got != wantVnum {
			t.Fatalf("step %d: vnum = %q, want %q (identical minimap must not warp anchored dead-reckoning)", step+1, got, wantVnum)
		}
	}

	// 3. Reconnecting unanchored in an identical all-dots room must NOT falsely snap to v:catalaunia:1,0.
	a2 := New()
	a2.InitSession(&testSessionAPI{w: w})
	a2.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "east": "?", "south": "?", "west": "?"},
	})
	for _, line := range identicalMM {
		a2.OnLine(line, line)
	}
	if a2.vmap.anchored {
		t.Fatalf("expected ambiguous all-dots minimap not to anchor unanchored session, got vnum=%q", a2.Snapshot().RoomVnum)
	}

	// 4. Stepping into any uniquely-named Catalaunia boss room immediately snaps to its exact Euclidean anchor!
	a2.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "The Yurt of Attila the Hun", "area": "Unknown", "terrain": "Inside",
		"exits": map[string]any{"west": "?"},
	})
	if got := a2.Snapshot().RoomVnum; got != "v:catalaunia:11,2" {
		t.Fatalf("boss room anchor vnum = %q, want v:catalaunia:11,2", got)
	}
}

func TestVirtualMapper_RevisitRepairsExitsAndCompletesReciprocalLinks(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	// Seed a stale room at v:catalaunia:1,0 with a bogus west link, an extra south exit, and an unlinked east exit.
	w.UpsertRoom(atlas.Room{
		MUD:         "kallisti",
		Vnum:        "v:catalaunia:1,0",
		AreaName:    "Catalaunia",
		Name:        "On the Catalaunian Fields",
		LastVisited: time.Now(),
		Exits: map[string]atlas.Exit{
			"west":  {FromVnum: "v:catalaunia:1,0", Direction: "west", ToVnum: "v:catalaunia:99,99"},
			"south": {FromVnum: "v:catalaunia:1,0", Direction: "south", ToVnum: "v:catalaunia:1,-1"},
			"east":  {FromVnum: "v:catalaunia:1,0", Direction: "east", ToVnum: ""},
		},
	})
	// Seed a scanned-only stub at v:catalaunia:1,1 that only knew its west exit.
	w.UpsertRoom(atlas.Room{
		MUD:      "kallisti",
		Vnum:     "v:catalaunia:1,1",
		AreaName: "Catalaunia",
		Name:     "On the Catalaunian Fields",
		Exits: map[string]atlas.Exit{
			"west": {FromVnum: "v:catalaunia:1,1", Direction: "west", ToVnum: "v:catalaunia:0,1"},
		},
	})

	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// Anchor at 0,-1 -> north to 0,0 -> east into 1,0 (which only has north/west/east).
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Emerging from the Strange Glade", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "south": "?"},
	})
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "Along the River", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "east": "?", "west": "?"},
	})
	a.OnLine("You ride north.", "You ride north.")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "west": "?", "east": "?"},
	})
	a.OnLine("You ride east.", "You ride east.")

	r10, ok := w.GetRoom("v:catalaunia:1,0")
	if !ok {
		t.Fatalf("expected v:catalaunia:1,0 in world")
	}
	if _, stillSouth := r10.Exits["south"]; stillSouth {
		t.Fatalf("expected stale south exit to be deleted on revisit, got %+v", r10.Exits)
	}
	if r10.Exits["west"].ToVnum != "v:catalaunia:0,0" {
		t.Fatalf("expected stale west exit repaired to v:catalaunia:0,0, got %+v", r10.Exits["west"])
	}
	if r10.Exits["north"].ToVnum != "v:catalaunia:1,1" {
		t.Fatalf("expected north exit linked to v:catalaunia:1,1, got %+v", r10.Exits["north"])
	}
	// Stub at 1,1 should now have its reciprocal south exit -> 1,0 so there is no half-corridor!
	r11, _ := w.GetRoom("v:catalaunia:1,1")
	if r11.Exits["south"].ToVnum != "v:catalaunia:1,0" {
		t.Fatalf("expected scanned stub 1,1 reciprocal south -> v:catalaunia:1,0, got %+v", r11.Exits)
	}
	// Visiting 2,0 from another direction should also repair 1,0's unlinked east -> 2,0!
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"north": "?", "west": "?"},
	})
	a.OnLine("You ride east.", "You ride east.")
	r10, _ = w.GetRoom("v:catalaunia:1,0")
	if r10.Exits["east"].ToVnum != "v:catalaunia:2,0" {
		t.Fatalf("expected 1,0 east exit linked to v:catalaunia:2,0, got %+v", r10.Exits["east"])
	}

	// Same-room refresh (`look` -> GMCP Room.Info + room header without moving) should also reconcile exits.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field",
		"exits": map[string]any{"west": "?"},
	})
	a.OnLine("On the Catalaunian Fields                              12pm | W -+-", "On the Catalaunian Fields                              12pm | W -+-")
	r20, _ := w.GetRoom("v:catalaunia:2,0")
	if _, stillNorth := r20.Exits["north"]; stillNorth {
		t.Fatalf("expected same-room refresh (`look`) to remove dropped north exit on v:catalaunia:2,0, got %+v", r20.Exits)
	}
}
