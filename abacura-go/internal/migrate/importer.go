package migrate

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	_ "modernc.org/sqlite"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
)

// ImportStats summarizes migrated records from legacy Python Abacura files.
type ImportStats struct {
	Rooms     int
	Exits     int
	Locations int
}

// ImportLegacyWorld imports rooms & exits from a legacy Python abacura-kallisti `world.db`
// into the modern unified Abacura Go SQLite database under the given mudName (default "kallisti").
func ImportLegacyWorld(legacyDBPath string, dst *storage.Store, mudName string) (ImportStats, error) {
	var stats ImportStats
	if mudName == "" {
		mudName = "kallisti"
	}
	src, err := sql.Open("sqlite", legacyDBPath+"?mode=ro")
	if err != nil {
		return stats, fmt.Errorf("open legacy db %s: %w", legacyDBPath, err)
	}
	defer src.Close()

	// Discover columns dynamically so older/newer legacy world.db schemas both import cleanly.
	roomCols, err := tableColumns(src, "rooms")
	if err != nil {
		return stats, fmt.Errorf("inspect legacy rooms table: %w", err)
	}
	if len(roomCols) == 0 {
		return stats, fmt.Errorf("no rooms table found in %s", legacyDBPath)
	}

	tx, err := dst.DB().Begin()
	if err != nil {
		return stats, err
	}
	defer func() { _ = tx.Rollback() }()

	insRoom, err := tx.Prepare(`
		INSERT INTO rooms(mud, vnum, area_name, name, terrain, metadata_json, last_visited)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(mud, vnum) DO UPDATE SET
			area_name=excluded.area_name, name=excluded.name,
			terrain=excluded.terrain, metadata_json=excluded.metadata_json,
			last_visited=excluded.last_visited
	`)
	if err != nil {
		return stats, err
	}
	defer insRoom.Close()

	rows, err := src.Query(`SELECT * FROM rooms`)
	if err != nil {
		return stats, fmt.Errorf("query legacy rooms: %w", err)
	}
	cols, _ := rows.Columns()
	rawVals := make([]any, len(cols))
	scanPtrs := make([]any, len(cols))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			rows.Close()
			return stats, err
		}
		rec := make(map[string]any, len(cols))
		for i, c := range cols {
			rec[strings.ToLower(c)] = rawVals[i]
		}
		vnum := asStr(rec["vnum"])
		if vnum == "" {
			continue
		}
		terrain := asStr(rec["terrain_name"])
		if terrain == "" {
			terrain = asStr(rec["terrain"])
		}
		meta := map[string]any{
			"bank":       asBool(rec["bank"]),
			"set_recall": asBool(rec["set_recall"]),
			"peaceful":   asBool(rec["peaceful"]),
			"deathtrap":  asBool(rec["deathtrap"]),
			"silent":     asBool(rec["silent"]),
			"wild_magic": asBool(rec["wild_magic"]),
			"regen_hp":   asBool(rec["regen_hp"]),
			"regen_mp":   asBool(rec["regen_mp"]),
			"regen_sp":   asBool(rec["regen_sp"]),
			"narrow":     asBool(rec["narrow"]),
			"no_magic":   asBool(rec["no_magic"]),
			"no_recall":  asBool(rec["no_recall"]),
		}
		metaBytes, _ := json.Marshal(meta)
		lastVisited := parseLegacyTime(asStr(rec["last_visited"]))

		if _, err := insRoom.Exec(mudName, vnum, asStr(rec["area_name"]), asStr(rec["name"]), terrain, string(metaBytes), lastVisited); err != nil {
			rows.Close()
			return stats, err
		}
		stats.Rooms++
	}
	rows.Close()

	// Import exits.
	insExit, err := tx.Prepare(`
		INSERT INTO exits(mud, from_vnum, direction, to_vnum, door, commands, weight, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(mud, from_vnum, direction) DO UPDATE SET
			to_vnum=excluded.to_vnum, door=excluded.door, commands=excluded.commands,
			weight=excluded.weight, metadata_json=excluded.metadata_json
	`)
	if err != nil {
		return stats, err
	}
	defer insExit.Close()

	eRows, err := src.Query(`SELECT * FROM exits`)
	if err == nil {
		eCols, _ := eRows.Columns()
		eVals := make([]any, len(eCols))
		ePtrs := make([]any, len(eCols))
		for i := range eVals {
			ePtrs[i] = &eVals[i]
		}
		for eRows.Next() {
			if err := eRows.Scan(ePtrs...); err != nil {
				break
			}
			rec := make(map[string]any, len(eCols))
			for i, c := range eCols {
				rec[strings.ToLower(c)] = eVals[i]
			}
			fromVnum := asStr(rec["from_vnum"])
			dir := asStr(rec["direction"])
			if fromVnum == "" || dir == "" {
				continue
			}
			meta := map[string]any{
				"closes":    asBool(rec["closes"]),
				"locks":     asBool(rec["locks"]),
				"key_name":  asStr(rec["key_name"]),
				"min_level": asInt(rec["min_level"]),
				"max_level": asInt(rec["max_level"]),
				"deathtrap": asBool(rec["deathtrap"]),
			}
			metaBytes, _ := json.Marshal(meta)
			weight := asFloat(rec["weight"])
			if _, err := insExit.Exec(mudName, fromVnum, dir, asStr(rec["to_vnum"]), asStr(rec["door"]), asStr(rec["commands"]), weight, string(metaBytes)); err == nil {
				stats.Exits++
			}
		}
		eRows.Close()
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

// ImportLegacyLocations imports a legacy `locations.toml` file into the unified SQLite `locations` table.
func ImportLegacyLocations(tomlPath string, dst *storage.Store, mudName string) (int, error) {
	if mudName == "" {
		mudName = "kallisti"
	}
	raw, err := os.ReadFile(tomlPath)
	if err != nil {
		return 0, fmt.Errorf("read locations %s: %w", tomlPath, err)
	}

	// Legacy locations.toml format is either `[category]` -> `name = "vnum"` or `[[locations]]` entries.
	var generic map[string]any
	if err := toml.Unmarshal(raw, &generic); err != nil {
		return 0, fmt.Errorf("parse locations %s: %w", tomlPath, err)
	}

	tx, err := dst.DB().Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
		INSERT INTO locations(mud, category, name, vnum, notes) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(mud, category, name) DO UPDATE SET vnum=excluded.vnum, notes=excluded.notes
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	count := 0
	for topKey, val := range generic {
		switch tv := val.(type) {
		case map[string]any:
			for name, v := range tv {
				vnum := ""
				notes := ""
				switch inner := v.(type) {
				case map[string]any:
					vnum = asStr(inner["vnum"])
					notes = asStr(inner["notes"])
				default:
					vnum = asStr(inner)
				}
				if vnum != "" {
					if _, err := stmt.Exec(mudName, topKey, name, vnum, notes); err == nil {
						count++
					}
				}
			}
		case []any:
			for _, elem := range tv {
				if em, ok := elem.(map[string]any); ok {
					cat := asStr(em["category"])
					if cat == "" {
						cat = topKey
					}
					name := asStr(em["name"])
					vnum := asStr(em["vnum"])
					notes := asStr(em["notes"])
					if name != "" && vnum != "" {
						if _, err := stmt.Exec(mudName, cat, name, vnum, notes); err == nil {
							count++
						}
					}
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// ImportLegacyConfig converts a legacy Python `~/.abacura` TOML config into the modern
// `~/.config/abacura/config.toml` format, preserving sessions, accounts, characters, and Kallisti settings.
func ImportLegacyConfig(legacyPath string, dstCfg *config.Config) (int, error) {
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return 0, fmt.Errorf("read legacy config %s: %w", legacyPath, err)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		return 0, fmt.Errorf("parse legacy config %s: %w", legacyPath, err)
	}

	if dstCfg.Sessions == nil {
		dstCfg.Sessions = make(map[string]config.SessionConfig)
	}

	imported := 0
	for section, val := range parsed {
		m, ok := val.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(section, "global") {
			if sd := asStr(m["sound_dir"]); sd != "" {
				dstCfg.Global.SoundDir = config.ExpandPath(sd)
			}
			continue
		}

		host := asStr(m["host"])
		port := asInt(m["port"])
		if host == "" || port <= 0 {
			continue
		}

		mudName := "generic"
		if strings.Contains(strings.ToLower(host), "kallistimud.com") {
			mudName = "kallisti"
		}
		if mods, ok := m["modules"].([]any); ok {
			for _, mod := range mods {
				if strings.Contains(strings.ToLower(asStr(mod)), "kallisti") {
					mudName = "kallisti"
				}
			}
		}

		sc := config.SessionConfig{
			Host:          host,
			Port:          port,
			MUD:           mudName,
			AccountName:   asStr(m["account_name"]),
			CharacterName: asStr(m["character_name"]),
			PasswordEnv:   "MUD_PASSWORD",
			UseGA:         asBool(m["ga"]),
			AutoReconnect: true,
			Autonomy:      config.AutonomyReadOnly,
		}
		if sc.AccountName == "" && sc.CharacterName == "" {
			sc.CharacterName = section
		}
		dstCfg.Sessions[section] = sc
		imported++
	}

	if err := dstCfg.Save(); err != nil {
		return imported, err
	}
	return imported, nil
}

func tableColumns(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols = append(cols, name)
		}
	}
	return cols, nil
}

func asStr(v any) string {
	switch tv := v.(type) {
	case nil:
		return ""
	case string:
		return tv
	case []byte:
		return string(tv)
	default:
		return fmt.Sprint(tv)
	}
}

func asBool(v any) bool {
	switch tv := v.(type) {
	case bool:
		return tv
	case int64:
		return tv != 0
	case int:
		return tv != 0
	case string:
		return tv == "1" || strings.EqualFold(tv, "true")
	default:
		return false
	}
}

func asInt(v any) int {
	switch tv := v.(type) {
	case int64:
		return int(tv)
	case int:
		return tv
	case float64:
		return int(tv)
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch tv := v.(type) {
	case float64:
		return tv
	case int64:
		return float64(tv)
	case int:
		return float64(tv)
	default:
		return 0
	}
}

func parseLegacyTime(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05",
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UnixNano()
		}
	}
	return 0
}
