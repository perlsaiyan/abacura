package bestiary

import (
	"path/filepath"
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
)

func TestNormalizeKey(t *testing.T) {
	cases := map[string]string{
		"A wall of flames":         "wall of flames",
		"  the   Spirit Paladin  ": "spirit paladin",
		"An armored warhorse":      "armored warhorse",
		"Attila the Hun":           "attila the hun",
		"a":                        "a",
		"   ":                      "",
	}
	for in, want := range cases {
		if got := NormalizeKey(in); got != want {
			t.Errorf("NormalizeKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRegistryObserveMergeAndPersistence(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "abacura.db"), 1000)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()

	reg := NewRegistry("kallisti", store.DB())

	// Initial observation: wall of flames blocker with custom nested metadata
	m, ok := reg.Observe(Observation{
		Name:      "A wall of flames",
		RoomVnum:  "13042",
		AreaName:  "High Tower of Sorcery",
		PrimaryKW: "elemental",
		Keywords:  []string{"fire", "elemental"},
		Tags:      []string{"Blocker", "Aggro"},
		Metadata: map[string]any{
			"align": "neutral",
			"harvest": map[string]any{
				"mat":       "ash",
				"best_qual": "good",
			},
		},
		RoomMeta: map[string]any{
			"blocks_dir": "e",
		},
	})
	if !ok {
		t.Fatal("expected Observe to succeed")
	}
	if m.Key != "wall of flames" {
		t.Fatalf("key = %q, want 'wall of flames'", m.Key)
	}
	if got := reg.Keyword("the wall of flames"); got != "elemental" {
		t.Fatalf("Keyword = %q, want 'elemental'", got)
	}

	// Second observation merges nested metadata without clobbering existing fields
	note := "Fire elemental posing as wall of flames"
	m2, ok := reg.Observe(Observation{
		Name:       "wall of flames",
		RoomVnum:   "13042",
		KillDelta:  2,
		RemoveTags: []string{"aggro"},
		Tags:       []string{"elemental"},
		Notes:      &note,
		Metadata: map[string]any{
			"avg_xp": 45000,
			"harvest": map[string]any{
				"count": 3,
			},
		},
	})
	if !ok {
		t.Fatal("expected second Observe to succeed")
	}
	if m2.Kills != 2 {
		t.Fatalf("kills = %d, want 2", m2.Kills)
	}
	if m2.Rooms["13042"].SeenCount != 2 {
		t.Fatalf("seen_count = %d, want 2", m2.Rooms["13042"].SeenCount)
	}
	if m2.Rooms["13042"].Metadata["blocks_dir"] != "e" {
		t.Fatalf("room metadata lost: %#v", m2.Rooms["13042"].Metadata)
	}
	harvest, _ := m2.Metadata["harvest"].(map[string]any)
	if harvest["mat"] != "ash" || harvest["count"] != 3 {
		t.Fatalf("nested metadata merge failed: %#v", harvest)
	}

	// Reload into a fresh Registry from the same SQLite DB (and verify MUD isolation!)
	reg2 := NewRegistry("kallisti", store.DB())
	n, err := reg2.LoadFromDB()
	if err != nil {
		t.Fatalf("LoadFromDB: %v", err)
	}
	if n != 1 {
		t.Fatalf("loaded = %d, want 1", n)
	}
	got, ok := reg2.Get("a wall of flames")
	if !ok {
		t.Fatal("expected reloaded mob to exist")
	}
	if got.Notes != note || got.Kills != 2 || got.KeywordOrEmpty() != "elemental" {
		t.Fatalf("reloaded mob mismatch: %+v", got)
	}
	if len(got.Tags) != 2 {
		t.Fatalf("expected tags [blocker elemental], got %v", got.Tags)
	}
	if inRoom := reg2.InRoom("13042"); len(inRoom) != 1 || inRoom[0].Key != "wall of flames" {
		t.Fatalf("InRoom(13042) = %+v", inRoom)
	}
	if inArea := reg2.InArea("high tower", 10); len(inArea) != 1 {
		t.Fatalf("InArea('high tower') = %+v", inArea)
	}
	if found := reg2.Search("elemental", "blocker", 10); len(found) != 1 {
		t.Fatalf("Search('elemental', 'blocker') = %+v", found)
	}

	// Different MUD namespace must stay isolated
	otherMud := NewRegistry("aardwolf", store.DB())
	if n2, err := otherMud.LoadFromDB(); err != nil || n2 != 0 {
		t.Fatalf("aardwolf LoadFromDB = (%d, %v), want (0, nil)", n2, err)
	}

	// Delete removes from both memory and DB
	if !reg2.Delete("A wall of flames") {
		t.Fatal("expected Delete to return true")
	}
	reg3 := NewRegistry("kallisti", store.DB())
	if n3, err := reg3.LoadFromDB(); err != nil || n3 != 0 {
		t.Fatalf("after Delete LoadFromDB = (%d, %v), want (0, nil)", n3, err)
	}
}

func (m Mob) KeywordOrEmpty() string {
	if len(m.Keywords) == 0 {
		return ""
	}
	return m.Keywords[0]
}
