package kallisti

import (
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
)

func TestWildernessRadarAutoSeedsTerrainAndPathfinds(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	a := New()
	a.ConfigureWorld(w)
	a.InitSession(&testSessionAPI{w: w})

	// Arrive on Wilderness Field vnum 83793 (x=105, y=39)
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "83793",
		"name":    "Field",
		"area":    "The Wilderness",
		"terrain": "Field",
		"exits":   map[string]any{"north": "?", "south": "?", "east": "?", "west": "?"},
	})

	radar := []string{
		"        ~~~~.....*...",
		"        ~~~~.....*...",
		"        ~~~~.....*...",
		"        ~~~~..@..*...",
		"        ~~~~.....(...",
		"        ~~~~.....^...",
		"        ~~~~.........",
		"< Pif | 9618h 10226m 5950s | fIHVS > ",
	}
	for _, line := range radar {
		a.OnLine(line, line)
	}

	var g WildernessGrid
	cx, cy, ok := g.Point("83793")
	if !ok {
		t.Fatalf("Point(83793) invalid")
	}

	// 3 tiles east of @ is '*' -> Forest
	forestVnum := g.VnumAt(cx+3, cy)
	if r, ok := w.GetRoom(forestVnum); !ok || r.Terrain != "Forest" {
		t.Fatalf("expected Forest stub at %s, got ok=%v room=%+v", forestVnum, ok, r)
	}
	// 3 tiles west of @ is '~' -> Water
	waterVnum := g.VnumAt(cx-3, cy)
	if r, ok := w.GetRoom(waterVnum); !ok || r.Terrain != "Water" {
		t.Fatalf("expected Water stub at %s, got ok=%v room=%+v", waterVnum, ok, r)
	}
	// 3 tiles east, 1 south is '(' -> Hills
	hillsVnum := g.VnumAt(cx+3, cy+1)
	if r, ok := w.GetRoom(hillsVnum); !ok || r.Terrain != "Hills" {
		t.Fatalf("expected Hills stub at %s, got ok=%v room=%+v", hillsVnum, ok, r)
	}
	// 3 tiles east, 2 south is '^' -> Mountains
	mtnVnum := g.VnumAt(cx+3, cy+2)
	if r, ok := w.GetRoom(mtnVnum); !ok || r.Terrain != "Mountains" {
		t.Fatalf("expected Mountains stub at %s, got ok=%v room=%+v", mtnVnum, ok, r)
	}

	// Verify FindPath routes seamlessly to an UNVISITED Wilderness tile 15 tiles east!
	farEast := g.VnumAt(cx+15, cy)
	resolved, ok := w.ResolveDestination(farEast)
	if !ok || resolved != farEast {
		t.Fatalf("ResolveDestination(%s) = (%q, %v), want (%q, true)", farEast, resolved, ok, farEast)
	}
	path, found := w.FindPath("83793", farEast, atlas.PathOptions{})
	if !found || path == nil || len(path.Commands()) != 15 {
		t.Fatalf("FindPath across unvisited Wilderness failed: found=%v path=%+v", found, path)
	}
}
