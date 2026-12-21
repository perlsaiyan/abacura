package migrate

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
)

func TestImportLegacyWorldAndLocations(t *testing.T) {
	dir := t.TempDir()
	legacyDBPath := filepath.Join(dir, "world.db")
	locsPath := filepath.Join(dir, "locations.toml")

	// Create a legacy Python abacura-kallisti world.db.
	src, err := sql.Open("sqlite", legacyDBPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.Exec(`
		CREATE TABLE rooms(vnum PRIMARY KEY, name, terrain_name, area_name, bank, peaceful, deathtrap, last_visited);
		CREATE TABLE exits(from_vnum, direction, to_vnum, door, closes, locks, weight, min_level, max_level, commands, PRIMARY KEY(from_vnum, direction));
		INSERT INTO rooms VALUES('3001', 'Temple Square', 'City', 'Midgaard City', 1, 1, 0, '2025-11-10 12:00:00');
		INSERT INTO rooms VALUES('3002', 'Market Street', 'City', 'Midgaard City', 0, 0, 0, '2025-11-10 12:01:00');
		INSERT INTO exits VALUES('3001', 'south', '3002', '', 0, 0, 1, 0, 110, '');
		INSERT INTO exits VALUES('3002', 'north', '3001', '', 0, 0, 1, 0, 110, '');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = src.Close()

	// Create a legacy locations.toml.
	if err := os.WriteFile(locsPath, []byte("[recall]\nmidgaard = \"3001\"\nmarket = \"3002\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dst, err := storage.Open(filepath.Join(dir, "abacura.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	stats, err := ImportLegacyWorld(legacyDBPath, dst, "kallisti")
	if err != nil {
		t.Fatalf("ImportLegacyWorld: %v", err)
	}
	if stats.Rooms != 2 || stats.Exits != 2 {
		t.Fatalf("expected 2 rooms and 2 exits, got %+v", stats)
	}

	locCount, err := ImportLegacyLocations(locsPath, dst, "kallisti")
	if err != nil || locCount != 2 {
		t.Fatalf("ImportLegacyLocations = (%d, %v), want (2, nil)", locCount, err)
	}

	// Verify imported world loads into atlas.World and pathfinds via bookmark name!
	w := atlas.NewWorld("kallisti", dst.DB())
	defer w.Close()
	n, err := w.LoadFromDB()
	if err != nil || n != 2 {
		t.Fatalf("LoadFromDB = (%d, %v), want (2, nil)", n, err)
	}
	dest, ok := w.ResolveDestination("recall.market")
	if !ok || dest != "3002" {
		t.Fatalf("ResolveDestination(recall.market) = (%q, %v), want (3002, true)", dest, ok)
	}
	path, found := w.FindPath("3001", dest, atlas.PathOptions{})
	if !found || path.Simplified() != "s" {
		t.Fatalf("FindPath(3001->3002) = (%v, %v), want 's'", found, path)
	}
}

func TestImportLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, ".abacura")
	legacyTOML := `
[global]
sound_dir = "~/sounds"

[kensho]
account_name = "satori"
character_name = "kensho"
modules = ["abacura_kallisti"]
host = "127.0.0.1"
port = 4000
`
	if err := os.WriteFile(legacyPath, []byte(legacyTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	dstCfg := config.DefaultConfig()
	dstCfg.FilePath = filepath.Join(dir, "config.toml")

	n, err := ImportLegacyConfig(legacyPath, dstCfg)
	if err != nil || n != 1 {
		t.Fatalf("ImportLegacyConfig = (%d, %v), want (1, nil)", n, err)
	}
	sc, ok := dstCfg.Session("kensho")
	if !ok || sc.MUD != "kallisti" || sc.AccountName != "satori" || sc.Port != 4000 {
		t.Fatalf("unexpected imported session: %+v (ok=%v)", sc, ok)
	}
}
