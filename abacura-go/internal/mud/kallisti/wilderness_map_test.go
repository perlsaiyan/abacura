package kallisti

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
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

func TestWildernessTerrainPersistsAcrossRestartAndWildGotoAvoidsMountains(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wild_persist.db")
	st, err := storage.Open(dbPath, 100)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer st.Close()

	// 1. Scan a radar map with a mountain wall right east of @, then close World (flushing async SQLite stubs).
	w1 := atlas.NewWorld("kallisti", st.DB())
	a1 := New()
	a1.ConfigureWorld(w1)
	a1.InitSession(&testSessionAPI{w: w1})

	// Pre-seed a visited room with custom name so we verify radar stubs NEVER clobber visited rooms.
	var g WildernessGrid
	cx, cy, _ := g.Point("83793")
	visitedVnum := g.VnumAt(cx+2, cy)
	w1.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: visitedVnum, AreaName: "The Wilderness", Name: "Custom Shrine", Terrain: "Field"})

	a1.OnGMCP("Room.Info", nil, map[string]any{
		"num":     "83793",
		"name":    "Field",
		"area":    "The Wilderness",
		"terrain": "Field",
	})
	radar := []string{
		"     .....^....",
		"     .....^....",
		"     ....@^....",
		"     .....^....",
		"     .....^....",
		"     ..........",
		"     ..........",
		"< Pif | 9618h 10226m > ",
	}
	for _, line := range radar {
		a1.OnLine(line, line)
	}
	w1.Close()

	// 2. Reopen a brand new World on the same SQLite DB and verify all scanned tiles survived!
	w2 := atlas.NewWorld("kallisti", st.DB())
	defer w2.Close()
	n, err := w2.LoadFromDB()
	if err != nil {
		t.Fatalf("LoadFromDB: %v", err)
	}
	if n < 50 {
		t.Fatalf("expected persisted Wilderness tiles >= 50, got %d", n)
	}
	wallVnum := g.VnumAt(cx+1, cy)
	if r, ok := w2.GetRoom(wallVnum); !ok || r.Terrain != "Mountains" {
		t.Fatalf("persisted mountain wall at %s missing: ok=%v room=%+v", wallVnum, ok, r)
	}
	if r, ok := w2.GetRoom(visitedVnum); !ok || r.Name != "Custom Shrine" {
		t.Fatalf("visited room %s was clobbered: ok=%v room=%+v", visitedVnum, ok, r)
	}

	// 3. Test #wildloc and #wildgoto routing around the persisted Mountain wall!
	cmds := automation.NewCommandRegistry()
	var outputs []string
	var queued []automation.Task
	api := &wildTestAPI{
		testSessionAPI: testSessionAPI{w: w2},
		cmds:           cmds,
		onOut:          func(s string) { outputs = append(outputs, s) },
		onEnq:          func(tk automation.Task) { queued = append(queued, tk) },
	}
	a2 := New()
	a2.ConfigureWorld(w2)
	a2.InitSession(api)
	a2.OnGMCP("Room.Info", nil, map[string]any{
		"num": "83793", "name": "Field", "area": "The Wilderness", "terrain": "Field",
	})

	// Round-trip orienteering coordinates across the Wilderness hole!
	for _, v := range []string{"82298", "83793", "87522", "87524", "95000"} {
		ox, oy, ok := g.OrienteeringPoint(v)
		if !ok {
			t.Fatalf("OrienteeringPoint(%s) failed", v)
		}
		if back := g.VnumFromOrienteering(ox, oy); back != v {
			t.Fatalf("round-trip %s -> (%d,%d) -> %s", v, ox, oy, back)
		}
	}

	if _, err := cmds.Execute("wildloc"); err != nil {
		t.Fatalf("#wildloc failed: %v", err)
	}
	if len(outputs) == 0 || !strings.Contains(outputs[len(outputs)-1], "Gummton Outpost") {
		t.Fatalf("unexpected #wildloc output: %v", outputs)
	}

	// Target is 2 tiles east (behind the mountain wall at cx+1, cy-2..cy+2 -> must detour south!)
	tx, ty, _ := g.OrienteeringPoint(g.VnumAt(cx+2, cy))
	if _, err := cmds.Execute("wildgoto " + itoa(tx) + " " + itoa(ty)); err != nil {
		t.Fatalf("#wildgoto failed: %v", err)
	}
	if len(queued) <= 2 {
		t.Fatalf("expected detour around mountain wall (>2 steps), got %d steps: %+v", len(queued), queued)
	}
	// Verify the first move is NOT east (which is Mountains!)
	if queued[0].Cmd == "east" {
		t.Fatalf("path walked straight into Mountains tile: %+v", queued)
	}
}

type wildTestAPI struct {
	testSessionAPI
	cmds  *automation.CommandRegistry
	onOut func(string)
	onEnq func(automation.Task)
}

func (w *wildTestAPI) OutputClient(text string)         { if w.onOut != nil { w.onOut(text) } }
func (w *wildTestAPI) EnqueueTask(t automation.Task) uint64 { if w.onEnq != nil { w.onEnq(t) }; return 1 }
func (w *wildTestAPI) RegisterCommand(c *automation.Command) {
	if w.cmds != nil {
		w.cmds.Register(c)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
