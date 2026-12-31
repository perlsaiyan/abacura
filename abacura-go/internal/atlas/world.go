package atlas

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// TerrainStyle defines how a terrain renders on minimaps and its default movement weight.
type TerrainStyle struct {
	Name       string
	Symbol     string
	FG         string // hex color e.g. "#31a32c"
	BG         string // hex color e.g. "#1c5d19"
	Weight     float64
	Impassable bool
}

// Exit represents a directional or command-based transition between rooms.
type Exit struct {
	FromVnum  string
	Direction string
	ToVnum    string
	Door      string
	Commands  string
	Weight    float64
	Closes    bool
	Locks     bool
	KeyName   string
	MinLevel  int
	MaxLevel  int
	Deathtrap bool
	Temporary bool
	Metadata  map[string]any
}

// NormalizeDoorKeyword collapses a MUD-displayed door phrase (e.g. "wooden door" from
// k5's fname_subunders("wooden_door")) to its single-token command keyword ("door").
// k5's do_open/do_close parse with two_object_arguments (splitting on spaces), so
// multi-word unquoted keywords break the direction argument; taking the last token
// matches both underscore-joined keywords via isname and asymmetric reverse exits.
func NormalizeDoorKeyword(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return "door"
	}
	return strings.ToLower(fields[len(fields)-1])
}

// EffectiveCommands returns the ordered MUD commands needed to traverse this exit.
func (e Exit) EffectiveCommands() []string {
	if e.Commands != "" {
		parts := strings.Split(e.Commands, ";")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if e.Closes || e.Door != "" {
		door := NormalizeDoorKeyword(e.Door)
		return []string{fmt.Sprintf("open %s %s", door, e.Direction), e.Direction}
	}
	switch e.Direction {
	case "north", "south", "east", "west", "up", "down":
		return []string{e.Direction[:1]}
	default:
		return []string{e.Direction}
	}
}

// Room represents a single mapped room in any MUD's world graph.
type Room struct {
	MUD           string
	Vnum          string
	AreaName      string
	Name          string
	Terrain       string
	LastVisited   time.Time
	LastHarvested time.Time
	// Common MUD room flags (stored cleanly in metadata_json in SQLite)
	Bank       bool
	SetRecall  bool
	Peaceful   bool
	Deathtrap  bool
	Silent     bool
	WildMagic  bool
	RegenHP    bool
	RegenMP    bool
	RegenSP    bool
	Narrow     bool
	NoMagic    bool
	NoRecall   bool
	Metadata   map[string]any
	Exits      map[string]Exit
}

// Location is a named bookmark pointing to a room vnum (e.g., "recall.midgaard").
type Location struct {
	MUD      string
	Category string
	Name     string
	Vnum     string
	Notes    string
}

// DynamicExitsFunc lets a MUD adapter supply computed/virtual exits (e.g., Kallisti Wilderness grid)
// without coupling the generic atlas to any specific MUD.
type DynamicExitsFunc func(vnum string) map[string]Exit

// HeuristicFunc provides an optional A* heuristic between two vnums (returns 0 for pure Dijkstra).
type HeuristicFunc func(fromVnum, toVnum string) float64

// World is a thread-safe, shared in-memory graph backed by async SQLite persistence.
// Multiple sessions share ONE World instance per MUD (zero duplicated RAM, zero DB lock contention!).
type World struct {
	mu           sync.RWMutex
	mudName      string
	db           *sql.DB
	rooms        map[string]*Room
	locations    map[string]Location // key: "category.name" (lowercased)
	terrains     map[string]TerrainStyle
	version      uint64
	dynamicExits DynamicExitsFunc
	heuristic    HeuristicFunc

	saveCh chan *Room
	stubCh chan []Room
	stopCh chan struct{}
	wg     sync.WaitGroup
	closed bool
}

// NewWorld creates a shared in-memory World for mudName. db may be nil for ephemeral in-memory use.
func NewWorld(mudName string, db *sql.DB) *World {
	if mudName == "" {
		mudName = "generic"
	}
	w := &World{
		mudName:   mudName,
		db:        db,
		rooms:     make(map[string]*Room),
		locations: make(map[string]Location),
		terrains:  DefaultTerrains(),
		saveCh:    make(chan *Room, 1024),
		stubCh:    make(chan []Room, 64),
		stopCh:    make(chan struct{}),
	}
	if db != nil {
		w.wg.Add(1)
		go w.saveLoop()
	}
	return w
}

func (w *World) MUDName() string { return w.mudName }

func (w *World) SetDynamicExits(fn DynamicExitsFunc) {
	w.mu.Lock()
	w.dynamicExits = fn
	w.mu.Unlock()
}

func (w *World) SetHeuristic(fn HeuristicFunc) {
	w.mu.Lock()
	w.heuristic = fn
	w.mu.Unlock()
}

func (w *World) SetTerrains(terrains map[string]TerrainStyle) {
	w.mu.Lock()
	w.terrains = terrains
	w.mu.Unlock()
}

// TerrainFor resolves a terrain name (or multi-word terrain like "Lush Forest") to its TerrainStyle.
func (w *World) TerrainFor(name string) TerrainStyle {
	w.mu.RLock()
	terrains := w.terrains
	w.mu.RUnlock()

	if ts, ok := terrains[name]; ok {
		return ts
	}
	words := strings.Fields(name)
	var best *TerrainStyle
	for _, word := range words {
		if ts, ok := terrains[word]; ok {
			if best == nil || ts.Weight > best.Weight {
				cp := ts
				best = &cp
			}
		}
	}
	if best != nil {
		return *best
	}
	return TerrainStyle{Name: name, Symbol: "?", FG: "#c0caf5", BG: "#24283b", Weight: 4}
}

// LoadFromDB loads all rooms, exits, and locations for this MUD into RAM.
func (w *World) LoadFromDB() (int, error) {
	if w.db == nil {
		return 0, nil
	}

	roomRows, err := w.db.Query(`
		SELECT vnum, area_name, name, terrain, metadata_json, last_visited
		FROM rooms WHERE mud = ?
	`, w.mudName)
	if err != nil {
		return 0, fmt.Errorf("load rooms: %w", err)
	}
	defer roomRows.Close()

	loaded := make(map[string]*Room)
	for roomRows.Next() {
		var r Room
		var metaStr string
		var lastVisited int64
		if err := roomRows.Scan(&r.Vnum, &r.AreaName, &r.Name, &r.Terrain, &metaStr, &lastVisited); err != nil {
			return 0, err
		}
		r.MUD = w.mudName
		if lastVisited > 0 {
			r.LastVisited = time.Unix(0, lastVisited)
		}
		r.Exits = make(map[string]Exit)
		applyRoomMetadata(&r, metaStr)
		loaded[r.Vnum] = &r
	}
	if err := roomRows.Err(); err != nil {
		return 0, err
	}

	exitRows, err := w.db.Query(`
		SELECT from_vnum, direction, to_vnum, door, commands, weight, metadata_json
		FROM exits WHERE mud = ?
	`, w.mudName)
	if err != nil {
		return 0, fmt.Errorf("load exits: %w", err)
	}
	defer exitRows.Close()

	for exitRows.Next() {
		var e Exit
		var metaStr string
		if err := exitRows.Scan(&e.FromVnum, &e.Direction, &e.ToVnum, &e.Door, &e.Commands, &e.Weight, &metaStr); err != nil {
			return 0, err
		}
		applyExitMetadata(&e, metaStr)
		if r, ok := loaded[e.FromVnum]; ok {
			r.Exits[e.Direction] = e
		}
	}
	if err := exitRows.Err(); err != nil {
		return 0, err
	}

	locRows, err := w.db.Query(`
		SELECT category, name, vnum, notes FROM locations WHERE mud = ?
	`, w.mudName)
	if err != nil {
		return 0, fmt.Errorf("load locations: %w", err)
	}
	defer locRows.Close()

	locs := make(map[string]Location)
	for locRows.Next() {
		var l Location
		l.MUD = w.mudName
		if err := locRows.Scan(&l.Category, &l.Name, &l.Vnum, &l.Notes); err != nil {
			return 0, err
		}
		locs[locationKey(l.Category, l.Name)] = l
	}

	w.mu.Lock()
	for vnum, r := range loaded {
		if _, exists := w.rooms[vnum]; !exists {
			w.rooms[vnum] = r
		}
	}
	for k, l := range locs {
		if _, exists := w.locations[k]; !exists {
			w.locations[k] = l
		}
	}
	w.version++
	w.mu.Unlock()

	return len(loaded), nil
}

// Version increments whenever rooms or exits change so minimap caches stay fresh.
func (w *World) Version() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.version
}

// RoomCount returns the number of loaded rooms in RAM.
func (w *World) RoomCount() int {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return len(w.rooms)
}

// GetRoom returns a shallow copy of the room (with merged dynamic exits if registered).
func (w *World) GetRoom(vnum string) (Room, bool) {
	w.mu.RLock()
	r, ok := w.rooms[vnum]
	dyn := w.dynamicExits
	if !ok {
		w.mu.RUnlock()
		return Room{}, false
	}
	cp := *cloneRoom(r)
	w.mu.RUnlock()

	if dyn != nil {
		for dir, ex := range dyn(vnum) {
			if _, exists := cp.Exits[dir]; !exists {
				cp.Exits[dir] = ex
			}
		}
	}
	return cp, true
}

// RoomsWithPrefix returns copies of all rooms whose Vnum starts with prefix.
func (w *World) RoomsWithPrefix(prefix string) []Room {
	w.mu.RLock()
	defer w.mu.RUnlock()
	var out []Room
	for vnum, r := range w.rooms {
		if strings.HasPrefix(vnum, prefix) {
			out = append(out, *cloneRoom(r))
		}
	}
	return out
}

// UpsertRoom updates a room in memory and schedules an async SQLite write.
func (w *World) UpsertRoom(r Room) {
	if r.Vnum == "" || r.Vnum == "?" {
		return
	}
	if r.MUD == "" {
		r.MUD = w.mudName
	}
	if r.Exits == nil {
		r.Exits = make(map[string]Exit)
	}

	cp := *cloneRoom(&r)
	for k, v := range cp.Exits {
		v.FromVnum = r.Vnum
		cp.Exits[k] = v
	}

	w.mu.Lock()
	w.rooms[r.Vnum] = &cp
	w.version++
	w.mu.Unlock()

	w.enqueueSave(cloneRoom(&cp))
}

// UpsertTerrainStubs bulk-inserts unseen rooms (e.g., from a 25x29 Wilderness ASCII radar)
// under a single lock so the TUI map pane renders surrounding terrain immediately without
// overwriting already-visited rooms, and schedules an async batched SQLite persist so
// explored Wilderness terrain survives client restarts.
func (w *World) UpsertTerrainStubs(stubs []Room) int {
	if len(stubs) == 0 {
		return 0
	}
	w.mu.Lock()
	added := 0
	var toPersist []Room
	for _, r := range stubs {
		if r.Vnum == "" || r.Vnum == "?" {
			continue
		}
		if existing, ok := w.rooms[r.Vnum]; ok {
			// Only fill missing terrain on unvisited stubs; never clobber visited rooms.
			if existing.Terrain == "" && r.Terrain != "" {
				existing.Terrain = r.Terrain
				if existing.AreaName == "" {
					existing.AreaName = r.AreaName
				}
				if existing.Name == "" {
					existing.Name = r.Name
				}
				added++
				if w.db != nil {
					toPersist = append(toPersist, Room{
						MUD:      existing.MUD,
						Vnum:     existing.Vnum,
						AreaName: existing.AreaName,
						Name:     existing.Name,
						Terrain:  existing.Terrain,
					})
				}
			}
			continue
		}
		if r.MUD == "" {
			r.MUD = w.mudName
		}
		if r.Exits == nil {
			r.Exits = make(map[string]Exit)
		}
		cp := *cloneRoom(&r)
		w.rooms[r.Vnum] = &cp
		added++
		if w.db != nil {
			toPersist = append(toPersist, Room{
				MUD:      cp.MUD,
				Vnum:     cp.Vnum,
				AreaName: cp.AreaName,
				Name:     cp.Name,
				Terrain:  cp.Terrain,
			})
		}
	}
	if added > 0 {
		w.version++
	}
	closed := w.closed
	w.mu.Unlock()

	if len(toPersist) > 0 && w.db != nil && !closed {
		select {
		case w.stubCh <- toPersist:
		default:
		}
	}
	return added
}

// DeleteRoom removes a room from memory and SQLite.
func (w *World) DeleteRoom(vnum string) {
	w.mu.Lock()
	delete(w.rooms, vnum)
	w.mu.Unlock()

	if w.db != nil {
		_, _ = w.db.Exec(`DELETE FROM exits WHERE mud = ? AND (from_vnum = ? OR to_vnum = ?)`, w.mudName, vnum, vnum)
		_, _ = w.db.Exec(`DELETE FROM rooms WHERE mud = ? AND vnum = ?`, w.mudName, vnum)
	}
}

// SetExit adds or modifies a directional exit on an existing room and persists asynchronously.
func (w *World) SetExit(vnum, direction, toVnum, door, commands string) bool {
	w.mu.Lock()
	r, ok := w.rooms[vnum]
	if !ok {
		w.mu.Unlock()
		return false
	}
	ex := r.Exits[direction]
	ex.FromVnum = vnum
	ex.Direction = direction
	if toVnum != "" {
		ex.ToVnum = toVnum
	}
	if door != "" {
		ex.Door = NormalizeDoorKeyword(door)
		ex.Closes = true
	}
	if commands != "" {
		ex.Commands = commands
	}
	if ex.MaxLevel == 0 {
		ex.MaxLevel = 110
	}
	r.Exits[direction] = ex
	cp := cloneRoom(r)
	w.mu.Unlock()

	w.enqueueSave(cp)
	return true
}

// DeleteExit removes a directional exit from a room.
func (w *World) DeleteExit(vnum, direction string) bool {
	w.mu.Lock()
	r, ok := w.rooms[vnum]
	if !ok {
		w.mu.Unlock()
		return false
	}
	if _, exists := r.Exits[direction]; !exists {
		w.mu.Unlock()
		return false
	}
	delete(r.Exits, direction)
	cp := cloneRoom(r)
	w.mu.Unlock()

	w.enqueueSave(cp)
	return true
}

// SearchRooms finds rooms whose name or area contains query (case-insensitive).
func (w *World) SearchRooms(query string, limit int) []Room {
	if limit <= 0 {
		limit = 25
	}
	q := strings.ToLower(strings.TrimSpace(query))
	w.mu.RLock()
	defer w.mu.RUnlock()

	var out []Room
	for _, r := range w.rooms {
		if q == "" || strings.Contains(strings.ToLower(r.Name), q) || strings.Contains(strings.ToLower(r.AreaName), q) || r.Vnum == q {
			out = append(out, *r)
			if len(out) >= limit {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Vnum < out[j].Vnum })
	return out
}

// ResolveDestination resolves either a direct room vnum or a named location ("category.name" or "name").
func (w *World) ResolveDestination(target string) (string, bool) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "", false
	}
	w.mu.RLock()
	defer w.mu.RUnlock()

	if _, ok := w.rooms[t]; ok {
		return t, true
	}
	if w.dynamicExits != nil && len(w.dynamicExits(t)) > 0 {
		return t, true
	}
	lt := strings.ToLower(t)
	if loc, ok := w.locations[lt]; ok {
		return loc.Vnum, true
	}
	for _, loc := range w.locations {
		if strings.ToLower(loc.Name) == lt {
			return loc.Vnum, true
		}
	}
	return "", false
}

// SetLocation adds or updates a named location bookmark.
func (w *World) SetLocation(loc Location) error {
	if loc.MUD == "" {
		loc.MUD = w.mudName
	}
	if loc.Category == "" {
		loc.Category = "general"
	}
	w.mu.Lock()
	w.locations[locationKey(loc.Category, loc.Name)] = loc
	w.mu.Unlock()

	if w.db != nil {
		_, err := w.db.Exec(`
			INSERT INTO locations(mud, category, name, vnum, notes) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(mud, category, name) DO UPDATE SET vnum=excluded.vnum, notes=excluded.notes
		`, loc.MUD, loc.Category, loc.Name, loc.Vnum, loc.Notes)
		return err
	}
	return nil
}

// LocationsForVnum returns all bookmarks pointing to vnum.
func (w *World) LocationsForVnum(vnum string) []Location {
	w.mu.RLock()
	defer w.mu.RUnlock()
	var out []Location
	for _, l := range w.locations {
		if l.Vnum == vnum {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return lKey(out[i]) < lKey(out[j]) })
	return out
}

// ListLocations returns all saved bookmarks sorted by category.name.
func (w *World) ListLocations() []Location {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]Location, 0, len(w.locations))
	for _, l := range w.locations {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return lKey(out[i]) < lKey(out[j]) })
	return out
}

// Close flushes pending async room saves cleanly.
func (w *World) Close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	close(w.stopCh)
	w.mu.Unlock()
	w.wg.Wait()
}

func (w *World) enqueueSave(r *Room) {
	if w.db == nil {
		return
	}
	select {
	case w.saveCh <- r:
	default:
	}
}

func (w *World) saveLoop() {
	defer w.wg.Done()

	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	pending := make(map[string]*Room)
	pendingStubs := make(map[string]Room)

	flush := func() {
		if len(pending) == 0 && len(pendingStubs) == 0 {
			return
		}
		tx, err := w.db.Begin()
		if err != nil {
			clear(pending)
			clear(pendingStubs)
			return
		}
		if len(pending) > 0 {
			roomStmt, err := tx.Prepare(`
				INSERT INTO rooms(mud, vnum, area_name, name, terrain, metadata_json, last_visited)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(mud, vnum) DO UPDATE SET
					area_name=excluded.area_name, name=excluded.name,
					terrain=excluded.terrain, metadata_json=excluded.metadata_json,
					last_visited=excluded.last_visited
			`)
			if err != nil {
				_ = tx.Rollback()
				clear(pending)
				clear(pendingStubs)
				return
			}
			delExitStmt, _ := tx.Prepare(`DELETE FROM exits WHERE mud = ? AND from_vnum = ?`)
			insExitStmt, _ := tx.Prepare(`
				INSERT INTO exits(mud, from_vnum, direction, to_vnum, door, commands, weight, metadata_json)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			`)

			for _, r := range pending {
				metaJSON := encodeRoomMetadata(r)
				_, _ = roomStmt.Exec(r.MUD, r.Vnum, r.AreaName, r.Name, r.Terrain, metaJSON, r.LastVisited.UnixNano())
				_, _ = delExitStmt.Exec(r.MUD, r.Vnum)
				for _, ex := range r.Exits {
					if ex.Temporary {
						continue
					}
					_, _ = insExitStmt.Exec(r.MUD, r.Vnum, ex.Direction, ex.ToVnum, ex.Door, ex.Commands, ex.Weight, encodeExitMetadata(ex))
				}
			}

			_ = roomStmt.Close()
			_ = delExitStmt.Close()
			_ = insExitStmt.Close()
		}

		if len(pendingStubs) > 0 {
			stubStmt, err := tx.Prepare(`
				INSERT INTO rooms(mud, vnum, area_name, name, terrain, metadata_json, last_visited)
				VALUES (?, ?, ?, ?, ?, '{}', 0)
				ON CONFLICT(mud, vnum) DO UPDATE SET
					terrain=excluded.terrain,
					area_name=CASE WHEN rooms.area_name = '' THEN excluded.area_name ELSE rooms.area_name END,
					name=CASE WHEN rooms.name = '' THEN excluded.name ELSE rooms.name END
				WHERE rooms.terrain = ''
			`)
			if err == nil {
				for vnum, r := range pendingStubs {
					if _, full := pending[vnum]; full {
						continue
					}
					_, _ = stubStmt.Exec(r.MUD, r.Vnum, r.AreaName, r.Name, r.Terrain)
				}
				_ = stubStmt.Close()
			}
		}

		_ = tx.Commit()
		clear(pending)
		clear(pendingStubs)
	}

	for {
		select {
		case r := <-w.saveCh:
			pending[r.Vnum] = r
			if len(pending) >= 64 {
				flush()
			}
		case batch := <-w.stubCh:
			for _, r := range batch {
				pendingStubs[r.Vnum] = r
			}
			if len(pendingStubs) >= 512 {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.stopCh:
			for {
				select {
				case r := <-w.saveCh:
					pending[r.Vnum] = r
				case batch := <-w.stubCh:
					for _, r := range batch {
						pendingStubs[r.Vnum] = r
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

func cloneRoom(r *Room) *Room {
	cp := *r
	cp.Exits = make(map[string]Exit, len(r.Exits))
	for k, v := range r.Exits {
		cp.Exits[k] = v
	}
	if r.Metadata != nil {
		cp.Metadata = make(map[string]any, len(r.Metadata))
		for k, v := range r.Metadata {
			if sl, ok := v.([]string); ok {
				cp.Metadata[k] = append([]string(nil), sl...)
			} else if slAny, ok := v.([]any); ok {
				cp.Metadata[k] = append([]any(nil), slAny...)
			} else {
				cp.Metadata[k] = v
			}
		}
	}
	return &cp
}

func locationKey(cat, name string) string {
	return strings.ToLower(cat + "." + name)
}

func lKey(l Location) string {
	return l.Category + "." + l.Name
}

type roomMetaPayload struct {
	Bank          bool           `json:"bank,omitempty"`
	SetRecall     bool           `json:"set_recall,omitempty"`
	Peaceful      bool           `json:"peaceful,omitempty"`
	Deathtrap     bool           `json:"deathtrap,omitempty"`
	Silent        bool           `json:"silent,omitempty"`
	WildMagic     bool           `json:"wild_magic,omitempty"`
	RegenHP       bool           `json:"regen_hp,omitempty"`
	RegenMP       bool           `json:"regen_mp,omitempty"`
	RegenSP       bool           `json:"regen_sp,omitempty"`
	Narrow        bool           `json:"narrow,omitempty"`
	NoMagic       bool           `json:"no_magic,omitempty"`
	NoRecall      bool           `json:"no_recall,omitempty"`
	LastHarvested int64          `json:"last_harvested,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
}

func encodeRoomMetadata(r *Room) string {
	p := roomMetaPayload{
		Bank:       r.Bank,
		SetRecall:  r.SetRecall,
		Peaceful:   r.Peaceful,
		Deathtrap:  r.Deathtrap,
		Silent:     r.Silent,
		WildMagic:  r.WildMagic,
		RegenHP:    r.RegenHP,
		RegenMP:    r.RegenMP,
		RegenSP:    r.RegenSP,
		Narrow:     r.Narrow,
		NoMagic:    r.NoMagic,
		NoRecall:   r.NoRecall,
		Extra:      r.Metadata,
	}
	if !r.LastHarvested.IsZero() {
		p.LastHarvested = r.LastHarvested.UnixNano()
	}
	b, _ := json.Marshal(p)
	return string(b)
}

func applyRoomMetadata(r *Room, raw string) {
	if raw == "" || raw == "{}" {
		return
	}
	var p roomMetaPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return
	}
	r.Bank = p.Bank
	r.SetRecall = p.SetRecall
	r.Peaceful = p.Peaceful
	r.Deathtrap = p.Deathtrap
	r.Silent = p.Silent
	r.WildMagic = p.WildMagic
	r.RegenHP = p.RegenHP
	r.RegenMP = p.RegenMP
	r.RegenSP = p.RegenSP
	r.Narrow = p.Narrow
	r.NoMagic = p.NoMagic
	r.NoRecall = p.NoRecall
	if p.LastHarvested > 0 {
		r.LastHarvested = time.Unix(0, p.LastHarvested)
	}
	r.Metadata = p.Extra
}

type exitMetaPayload struct {
	Closes    bool           `json:"closes,omitempty"`
	Locks     bool           `json:"locks,omitempty"`
	KeyName   string         `json:"key_name,omitempty"`
	MinLevel  int            `json:"min_level,omitempty"`
	MaxLevel  int            `json:"max_level,omitempty"`
	Deathtrap bool           `json:"deathtrap,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
}

func encodeExitMetadata(e Exit) string {
	b, _ := json.Marshal(exitMetaPayload{
		Closes:    e.Closes,
		Locks:     e.Locks,
		KeyName:   e.KeyName,
		MinLevel:  e.MinLevel,
		MaxLevel:  e.MaxLevel,
		Deathtrap: e.Deathtrap,
		Extra:     e.Metadata,
	})
	return string(b)
}

func applyExitMetadata(e *Exit, raw string) {
	e.MaxLevel = 110
	if raw == "" || raw == "{}" {
		return
	}
	var p exitMetaPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return
	}
	e.Closes = p.Closes
	e.Locks = p.Locks
	e.KeyName = p.KeyName
	e.MinLevel = p.MinLevel
	if p.MaxLevel > 0 {
		e.MaxLevel = p.MaxLevel
	}
	e.Deathtrap = p.Deathtrap
	e.Metadata = p.Extra
}

// DefaultTerrains provides standard MUD terrain colors & movement weights (compatible with Kallisti & generic MUDs).
func DefaultTerrains() map[string]TerrainStyle {
	list := []TerrainStyle{
		{Name: "Air", Symbol: ".", FG: "#646464", BG: "#b1b1b1", Weight: 1},
		{Name: "Arctic", Symbol: "░", FG: "#f0f0ff", BG: "#c8c8d6", Weight: 7},
		{Name: "Astral", Symbol: ".", FG: "#323232", BG: "#b1b1b1", Weight: 3},
		{Name: "Beach", Symbol: "~", FG: "#ffef9e", BG: "#eedf93", Weight: 4},
		{Name: "Bridge", Symbol: "=", FG: "#e6e6e6", BG: "#7a4f32", Weight: 1},
		{Name: "City", Symbol: "+", FG: "#c8dcc8", BG: "#282a2e", Weight: 2},
		{Name: "Desert", Symbol: ".", FG: "#8f7654", BG: "#f3cb93", Weight: 4},
		{Name: "Fence", Symbol: "|", FG: "#32c832", BG: "#ffffff", Weight: 3},
		{Name: "Field", Symbol: ".", FG: "#4d8e4a", BG: "#5ba358", Weight: 3},
		{Name: "Forest", Symbol: "⊛", FG: "#31a32c", BG: "#1c5d19", Weight: 3},
		{Name: "ForestJungle", Symbol: "◉", FG: "#3ecc37", BG: "#1c5d19", Weight: 4},
		{Name: "Hills", Symbol: "◠", FG: "#4e760a", BG: "#79a358", Weight: 5},
		{Name: "Ice", Symbol: "▒", FG: "#c8c8dc", BG: "#f0f0ff", Weight: 5},
		{Name: "Inside", Symbol: "o", FG: "#dcc8c8", BG: "#4b4a4b", Weight: 1},
		{Name: "Jungle", Symbol: "◉", FG: "#2ded1e", BG: "#1c8f19", Weight: 7},
		{Name: "Lava", Symbol: "≈", FG: "#d45b04", BG: "#c80000", Weight: 99, Impassable: true},
		{Name: "Lush", Symbol: "x", FG: "#2dff1e", BG: "#1c8f19", Weight: 3},
		{Name: "Mountains", Symbol: "◭", FG: "#3b2604", BG: "#796e5b", Weight: 9},
		{Name: "Pasture", Symbol: ".", FG: "#c6cf69", BG: "#5ba358", Weight: 3},
		{Name: "Path", Symbol: "-", FG: "#857e7a", BG: "#5c3114", Weight: 1},
		{Name: "Peak", Symbol: "^", FG: "#f5faff", BG: "#655a47", Weight: 99, Impassable: true},
		{Name: "Planar", Symbol: ".", FG: "#3c3c3c", BG: "#b1b1b1", Weight: 1},
		{Name: "Portal", Symbol: "&", FG: "#969696", BG: "#ffffff", Weight: 1},
		{Name: "Snow", Symbol: "❄", FG: "#f5faff", BG: "#e6e6fa", Weight: 5},
		{Name: "Stairs", Symbol: "▟", FG: "#dcc8c8", BG: "#4b4a4b", Weight: 4},
		{Name: "Swamp", Symbol: "~", FG: "#1a3d20", BG: "#375f55", Weight: 8},
		{Name: "Tundra", Symbol: ".", FG: "#f5faff", BG: "#dcdcdc", Weight: 5},
		{Name: "Underground", Symbol: "o", FG: "#a0a0a0", BG: "#373737", Weight: 3},
		{Name: "Underwater", Symbol: "~", FG: "#2892ed", BG: "#165e9c", Weight: 7},
		{Name: "Shallow", Symbol: "~", FG: "#5fd4f5", BG: "#5aa4e4", Weight: 6},
		{Name: "Water", Symbol: "~", FG: "#3e86f0", BG: "#347cdc", Weight: 6},
		{Name: "Deep", Symbol: "≃", FG: "#529aff", BG: "#2a68d2", Weight: 6},
		{Name: "Ocean", Symbol: "≅", FG: "#66aeff", BG: "#1a397d", Weight: 99, Impassable: true},
	}
	m := make(map[string]TerrainStyle, len(list))
	for _, t := range list {
		m[t.Name] = t
	}
	return m
}
