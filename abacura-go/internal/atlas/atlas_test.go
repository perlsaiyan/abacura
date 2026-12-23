package atlas

import (
	"fmt"
	"strings"
	"testing"
)

func buildGridWorld(size int) *World {
	w := NewWorld("test", nil)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			id := fmt.Sprintf("%d", y*size+x+1)
			exits := make(map[string]Exit)
			if x > 0 {
				exits["west"] = Exit{FromVnum: id, Direction: "west", ToVnum: fmt.Sprintf("%d", y*size+(x-1)+1), MaxLevel: 110}
			}
			if x+1 < size {
				exits["east"] = Exit{FromVnum: id, Direction: "east", ToVnum: fmt.Sprintf("%d", y*size+(x+1)+1), MaxLevel: 110}
			}
			if y > 0 {
				exits["north"] = Exit{FromVnum: id, Direction: "north", ToVnum: fmt.Sprintf("%d", (y-1)*size+x+1), MaxLevel: 110}
			}
			if y+1 < size {
				exits["south"] = Exit{FromVnum: id, Direction: "south", ToVnum: fmt.Sprintf("%d", (y+1)*size+x+1), MaxLevel: 110}
			}
			w.UpsertRoom(Room{
				MUD:      "test",
				Vnum:     id,
				Name:     "Room " + id,
				AreaName: "Grid",
				Terrain:  "City",
				Exits:    exits,
			})
		}
	}
	return w
}

func TestPathfindingAvoidsDeathtrapsAndLocks(t *testing.T) {
	w := buildGridWorld(5)
	// Make room 2 (direct east from 1) a deathtrap so path must detour south.
	r2, _ := w.GetRoom("2")
	r2.Deathtrap = true
	w.UpsertRoom(r2)

	path, ok := w.FindPath("1", "3", PathOptions{})
	if !ok {
		t.Fatalf("expected detour path from 1 to 3")
	}
	for _, s := range path.Steps {
		if s.Exit.ToVnum == "2" {
			t.Fatalf("path routed through deathtrap room 2: %s", path.Simplified())
		}
	}
	if len(path.Steps) != 4 {
		t.Fatalf("expected 4-step detour (s;2e;n), got %d (%s)", len(path.Steps), path.Simplified())
	}
}

func TestMinimapRenderingModes(t *testing.T) {
	w := buildGridWorld(15)
	for _, style := range []MapStyle{MapStyle3x3, MapStyle5x3, MapStyle1x1, MapStyleWilderness} {
		out := w.RenderMap("113", 30, 15, style, style == MapStyleWilderness)
		if strings.TrimSpace(out) == "" {
			t.Fatalf("expected non-empty map for style %q", style)
		}
	}
}

func BenchmarkBFSMinimap(b *testing.B) {
	w := buildGridWorld(60)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = w.BuildBFSGrid("1830", 30, 15)
	}
}

func BenchmarkPathfindGrid(b *testing.B) {
	w := buildGridWorld(50) // 2,500 rooms
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p, ok := w.FindPath("1", "2500", PathOptions{})
		if !ok || len(p.Steps) == 0 {
			b.Fatal("path not found")
		}
	}
}

func TestRenderTileImage(t *testing.T) {
	w := buildGridWorld(10)
	r, _ := w.GetRoom("55")
	r.Bank = true
	r.Terrain = "Forest Path"
	ex := r.Exits["north"]
	ex.Locks = true
	r.Exits["north"] = ex
	w.UpsertRoom(r)

	img := w.RenderTileImage("55", 26, 12, 24)
	if img == nil || img.Bounds().Dx() < 72 || img.Bounds().Dy() < 72 {
		t.Fatalf("unexpected tile image bounds: %v", img)
	}

	// Verify RoomAtCell resolves center click back to room 55 in both tiles and 3x3 modes!
	if r, ok := w.RoomAtCell("55", 26, 12, 13, 6, MapStyleTiles, 24, false); !ok || r.Vnum != "55" {
		t.Fatalf("RoomAtCell(tiles center) = (%q, %v), want (55, true)", r.Vnum, ok)
	}
	if r, ok := w.RoomAtCell("55", 27, 15, 13, 7, MapStyle3x3, 24, false); !ok || r.Vnum != "55" {
		t.Fatalf("RoomAtCell(3x3 center) = (%q, %v), want (55, true)", r.Vnum, ok)
	}
}

func TestImmortalPathfindingIgnoresLevelAndLockedGates(t *testing.T) {
	w := NewWorld("kallisti", nil)
	w.UpsertRoom(atlasRoom("1", map[string]Exit{
		"north": {FromVnum: "1", Direction: "north", ToVnum: "2", MaxLevel: 50, Locks: true},
	}))
	w.UpsertRoom(atlasRoom("2", nil))

	// Mortal L99 blocked by MaxLevel:50 & Locks:true.
	if _, ok := w.FindPath("1", "2", PathOptions{CharLevel: 99}); ok {
		t.Fatalf("expected L99 mortal to be blocked by MaxLevel:50 + locked exit")
	}
	// Immortal L219 (IMM01) must path straight through!
	p, ok := w.FindPath("1", "2", PathOptions{CharLevel: 219})
	if !ok || len(p.Steps) != 1 {
		t.Fatalf("expected Imm L219 path to succeed, got ok=%v path=%+v", ok, p)
	}
}

func atlasRoom(vnum string, exits map[string]Exit) Room {
	return Room{MUD: "kallisti", Vnum: vnum, Name: "Room " + vnum, Exits: exits}
}

func BenchmarkRenderTileImage(b *testing.B) {
	w := buildGridWorld(30)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img := w.RenderTileImage("465", 28, 15, 24)
		if img == nil {
			b.Fatal("nil tile image")
		}
	}
}

func buildWildernessWorld(size int) *World {
	w := NewWorld("kallisti", nil)
	terrains := []string{"Field", "Field", "Forest", "Forest", "Hills", "Water", "Mountains", "Desert", "Bridge"}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			id := fmt.Sprintf("%d", 70000+y*351+x)
			exits := make(map[string]Exit)
			if x > 0 {
				exits["west"] = Exit{FromVnum: id, Direction: "west", ToVnum: fmt.Sprintf("%d", 70000+y*351+(x-1)), MaxLevel: 110}
			}
			if x+1 < size {
				exits["east"] = Exit{FromVnum: id, Direction: "east", ToVnum: fmt.Sprintf("%d", 70000+y*351+(x+1)), MaxLevel: 110}
			}
			if y > 0 {
				exits["north"] = Exit{FromVnum: id, Direction: "north", ToVnum: fmt.Sprintf("%d", 70000+(y-1)*351+x), MaxLevel: 110}
			}
			if y+1 < size {
				exits["south"] = Exit{FromVnum: id, Direction: "south", ToVnum: fmt.Sprintf("%d", 70000+(y+1)*351+x), MaxLevel: 110}
			}
			// Cluster biomes in 4x4 patches so grouped interior & border blending both get exercised!
			tIdx := ((y / 4) * 3 + (x / 4)) % len(terrains)
			w.UpsertRoom(Room{
				MUD:      "kallisti",
				Vnum:     id,
				Name:     terrains[tIdx],
				AreaName: "The Wilderness",
				Terrain:  terrains[tIdx],
				Exits:    exits,
			})
		}
	}
	return w
}

func TestRenderTileImageWildernessSeamless(t *testing.T) {
	w := buildWildernessWorld(25)
	center := fmt.Sprintf("%d", 70000+12*351+12)
	img := w.RenderTileImage(center, 28, 15, 24)
	if img == nil || img.Bounds().Dx() < 72 || img.Bounds().Dy() < 72 {
		t.Fatalf("unexpected wilderness tile image bounds: %v", img)
	}
	// Verify seamless edge-to-edge tiles: pixel on boundary between two adjacent tiles should NOT be fog-of-war black.
	edgeCol := img.RGBAAt(24, 24)
	if edgeCol.R == 20 && edgeCol.G == 21 && edgeCol.B == 32 {
		t.Fatalf("expected seamless merged wilderness tile across boundary, got fog color %+v", edgeCol)
	}
}

func BenchmarkRenderTileImageWilderness(b *testing.B) {
	w := buildWildernessWorld(30)
	center := fmt.Sprintf("%d", 70000+15*351+15)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img := w.RenderTileImage(center, 28, 15, 24)
		if img == nil {
			b.Fatal("nil wilderness tile image")
		}
	}
}
