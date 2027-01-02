package bestiary

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// RoomSighting records where a mob has been observed, plus optional room-scoped metadata
// (e.g. exit direction blocked in that room, spawn-only flags, patrol waypoints).
type RoomSighting struct {
	RoomVnum  string         `json:"room_vnum"`
	AreaName  string         `json:"area_name,omitempty"`
	SeenCount int64          `json:"seen_count"`
	LastSeen  int64          `json:"last_seen"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// Mob is a MUD-agnostic bestiary record. Universal fields live in indexed columns;
// MUD- or script-specific traits (alignment, harvest materials, avg XP, immunities,
// faction, respawn timer, loot tables, etc.) live in Metadata.
type Mob struct {
	MUD       string                  `json:"mud"`
	Key       string                  `json:"key"`
	Name      string                  `json:"name"`
	Keywords  []string                `json:"keywords,omitempty"`
	Tags      []string                `json:"tags,omitempty"`
	Kills     int64                   `json:"kills"`
	DeathsTo  int64                   `json:"deaths_to"`
	Notes     string                  `json:"notes,omitempty"`
	Metadata  map[string]any          `json:"metadata,omitempty"`
	FirstSeen int64                   `json:"first_seen"`
	LastSeen  int64                   `json:"last_seen"`
	Rooms     map[string]RoomSighting `json:"rooms,omitempty"`
}

// Observation describes a partial incremental update to merge into a Mob entry.
type Observation struct {
	Name       string
	Key        string
	RoomVnum   string
	AreaName   string
	PrimaryKW  string
	Keywords   []string
	Tags       []string
	RemoveTags []string
	KillDelta  int64
	DeathDelta int64
	SeenDelta  int64
	Notes      *string
	Metadata   map[string]any
	RoomMeta   map[string]any
}

// Registry is a thread-safe, MUD-scoped mob registry backed by SQLite (optional).
// One Registry is shared across all sessions connected to the same MUD.
type Registry struct {
	mu   sync.RWMutex
	mud  string
	db   *sql.DB
	mobs map[string]*Mob
}

// NewRegistry creates an in-memory Mob Registry scoped to mudName with optional SQLite persistence.
func NewRegistry(mudName string, db *sql.DB) *Registry {
	mudName = strings.TrimSpace(strings.ToLower(mudName))
	if mudName == "" {
		mudName = "generic"
	}
	return &Registry{
		mud:  mudName,
		db:   db,
		mobs: make(map[string]*Mob),
	}
}

// MUD returns the MUD namespace for this registry.
func (r *Registry) MUD() string { return r.mud }

// NormalizeKey converts a raw mob short description into a canonical lookup key:
// lowercased, collapsed whitespace, with leading English articles stripped.
func NormalizeKey(name string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(name)))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 1 {
		switch fields[0] {
		case "a", "an", "the":
			fields = fields[1:]
		}
	}
	return strings.Join(fields, " ")
}

// LoadFromDB hydrates the in-memory registry from the SQLite `mobs` and `mob_rooms` tables.
func (r *Registry) LoadFromDB() (int, error) {
	if r.db == nil {
		return 0, nil
	}

	rows, err := r.db.Query(`
		SELECT mob_key, name, keywords_json, tags_json, kills, deaths_to, notes, metadata_json, first_seen, last_seen
		FROM mobs
		WHERE mud = ?
	`, r.mud)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	loaded := make(map[string]*Mob)
	for rows.Next() {
		var key, name, kwJSON, tagJSON, notes, metaJSON string
		var kills, deaths, firstSeen, lastSeen int64
		if err := rows.Scan(&key, &name, &kwJSON, &tagJSON, &kills, &deaths, &notes, &metaJSON, &firstSeen, &lastSeen); err != nil {
			return 0, err
		}
		m := &Mob{
			MUD:       r.mud,
			Key:       key,
			Name:      name,
			Kills:     kills,
			DeathsTo:  deaths,
			Notes:     notes,
			FirstSeen: firstSeen,
			LastSeen:  lastSeen,
			Rooms:     make(map[string]RoomSighting),
		}
		_ = json.Unmarshal([]byte(kwJSON), &m.Keywords)
		_ = json.Unmarshal([]byte(tagJSON), &m.Tags)
		if metaJSON != "" && metaJSON != "{}" {
			var meta map[string]any
			if json.Unmarshal([]byte(metaJSON), &meta) == nil && len(meta) > 0 {
				m.Metadata = meta
			}
		}
		loaded[key] = m
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	rrows, err := r.db.Query(`
		SELECT mob_key, room_vnum, area_name, seen_count, last_seen, metadata_json
		FROM mob_rooms
		WHERE mud = ?
	`, r.mud)
	if err != nil {
		return 0, err
	}
	defer rrows.Close()

	for rrows.Next() {
		var key, vnum, area, metaJSON string
		var seen, lastSeen int64
		if err := rrows.Scan(&key, &vnum, &area, &seen, &lastSeen, &metaJSON); err != nil {
			return 0, err
		}
		m, ok := loaded[key]
		if !ok {
			continue
		}
		rs := RoomSighting{
			RoomVnum:  vnum,
			AreaName:  area,
			SeenCount: seen,
			LastSeen:  lastSeen,
		}
		if metaJSON != "" && metaJSON != "{}" {
			var meta map[string]any
			if json.Unmarshal([]byte(metaJSON), &meta) == nil && len(meta) > 0 {
				rs.Metadata = meta
			}
		}
		m.Rooms[vnum] = rs
	}
	if err := rrows.Err(); err != nil {
		return 0, err
	}

	r.mu.Lock()
	for k, m := range loaded {
		if existing, ok := r.mobs[k]; ok {
			// Preserve any live observations made before async LoadFromDB finished.
			mergeLoadedIntoLive(existing, m)
		} else {
			r.mobs[k] = m
		}
	}
	count := len(r.mobs)
	r.mu.Unlock()
	return count, nil
}

func mergeLoadedIntoLive(live, disk *Mob) {
	if live.Name == "" {
		live.Name = disk.Name
	}
	if disk.FirstSeen > 0 && (live.FirstSeen == 0 || disk.FirstSeen < live.FirstSeen) {
		live.FirstSeen = disk.FirstSeen
	}
	if disk.LastSeen > live.LastSeen {
		live.LastSeen = disk.LastSeen
	}
	live.Kills += disk.Kills
	live.DeathsTo += disk.DeathsTo
	if live.Notes == "" {
		live.Notes = disk.Notes
	}
	for _, kw := range disk.Keywords {
		live.Keywords = appendUniqueCI(live.Keywords, kw)
	}
	for _, tag := range disk.Tags {
		live.Tags = appendUniqueLower(live.Tags, tag)
	}
	if len(disk.Metadata) > 0 {
		merged := cloneMap(disk.Metadata)
		mergeMapInto(merged, live.Metadata)
		live.Metadata = merged
	}
	if live.Rooms == nil {
		live.Rooms = make(map[string]RoomSighting)
	}
	for vnum, drs := range disk.Rooms {
		if lrs, ok := live.Rooms[vnum]; ok {
			lrs.SeenCount += drs.SeenCount
			if drs.LastSeen > lrs.LastSeen {
				lrs.LastSeen = drs.LastSeen
			}
			if lrs.AreaName == "" {
				lrs.AreaName = drs.AreaName
			}
			if len(drs.Metadata) > 0 {
				m := cloneMap(drs.Metadata)
				mergeMapInto(m, lrs.Metadata)
				lrs.Metadata = m
			}
			live.Rooms[vnum] = lrs
		} else {
			live.Rooms[vnum] = cloneSighting(drs)
		}
	}
}

// Count returns total registered mobs for this MUD.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.mobs)
}

// Observe merges an observation into the registry and writes through to SQLite.
func (r *Registry) Observe(obs Observation) (Mob, bool) {
	key := NormalizeKey(obs.Key)
	if key == "" {
		key = NormalizeKey(obs.Name)
	}
	if key == "" {
		return Mob{}, false
	}

	now := time.Now().Unix()
	displayName := strings.TrimSpace(obs.Name)
	if displayName == "" {
		displayName = key
	}

	r.mu.Lock()
	m, exists := r.mobs[key]
	if !exists {
		m = &Mob{
			MUD:       r.mud,
			Key:       key,
			Name:      displayName,
			FirstSeen: now,
			LastSeen:  now,
			Rooms:     make(map[string]RoomSighting),
		}
		r.mobs[key] = m
	} else {
		if obs.Name != "" && (m.Name == "" || m.Name == m.Key) {
			m.Name = displayName
		}
		m.LastSeen = now
	}

	if kw := strings.TrimSpace(obs.PrimaryKW); kw != "" {
		m.Keywords = prependUniqueCI(m.Keywords, kw)
	}
	for _, kw := range obs.Keywords {
		if t := strings.TrimSpace(kw); t != "" {
			m.Keywords = appendUniqueCI(m.Keywords, t)
		}
	}
	for _, tag := range obs.Tags {
		if t := strings.ToLower(strings.TrimSpace(tag)); t != "" {
			m.Tags = appendUniqueLower(m.Tags, t)
		}
	}
	if len(obs.RemoveTags) > 0 && len(m.Tags) > 0 {
		rm := make(map[string]bool, len(obs.RemoveTags))
		for _, t := range obs.RemoveTags {
			rm[strings.ToLower(strings.TrimSpace(t))] = true
		}
		kept := m.Tags[:0]
		for _, t := range m.Tags {
			if !rm[t] {
				kept = append(kept, t)
			}
		}
		m.Tags = kept
	}
	if obs.KillDelta != 0 {
		m.Kills += obs.KillDelta
		if m.Kills < 0 {
			m.Kills = 0
		}
	}
	if obs.DeathDelta != 0 {
		m.DeathsTo += obs.DeathDelta
		if m.DeathsTo < 0 {
			m.DeathsTo = 0
		}
	}
	if obs.Notes != nil {
		m.Notes = strings.TrimSpace(*obs.Notes)
	}
	if len(obs.Metadata) > 0 {
		if m.Metadata == nil {
			m.Metadata = make(map[string]any)
		}
		mergeMapInto(m.Metadata, obs.Metadata)
	}

	var updatedRoom *RoomSighting
	if vnum := strings.TrimSpace(obs.RoomVnum); vnum != "" && vnum != "?" {
		if m.Rooms == nil {
			m.Rooms = make(map[string]RoomSighting)
		}
		rs := m.Rooms[vnum]
		rs.RoomVnum = vnum
		if area := strings.TrimSpace(obs.AreaName); area != "" {
			rs.AreaName = area
		}
		delta := obs.SeenDelta
		if delta == 0 {
			delta = 1
		}
		if delta > 0 {
			rs.SeenCount += delta
		}
		rs.LastSeen = now
		if len(obs.RoomMeta) > 0 {
			if rs.Metadata == nil {
				rs.Metadata = make(map[string]any)
			}
			mergeMapInto(rs.Metadata, obs.RoomMeta)
		}
		m.Rooms[vnum] = rs
		cp := cloneSighting(rs)
		updatedRoom = &cp
	}

	snap := cloneMob(m)
	r.mu.Unlock()

	r.persistMob(snap, updatedRoom)
	return snap, true
}

// Get retrieves a mob by display name, normalized key, or exact keyword fallback.
func (r *Registry) Get(nameOrKey string) (Mob, bool) {
	key := NormalizeKey(nameOrKey)
	if key == "" {
		return Mob{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if m, ok := r.mobs[key]; ok {
		return cloneMob(m), true
	}
	// Exact case-insensitive match on raw Name if different from normalized key.
	q := strings.ToLower(strings.TrimSpace(nameOrKey))
	for _, m := range r.mobs {
		if strings.ToLower(m.Name) == q {
			return cloneMob(m), true
		}
	}
	return Mob{}, false
}

// Keyword returns the primary targeting keyword for a mob (Keywords[0]), or "" if unknown.
func (r *Registry) Keyword(nameOrKey string) string {
	m, ok := r.Get(nameOrKey)
	if !ok || len(m.Keywords) == 0 {
		return ""
	}
	return m.Keywords[0]
}

// SetKeyword promotes kw to the front of Keywords[0] for nameOrKey (creating the mob if needed).
func (r *Registry) SetKeyword(nameOrKey, kw string) (Mob, bool) {
	kw = strings.TrimSpace(kw)
	if kw == "" {
		return Mob{}, false
	}
	return r.Observe(Observation{Name: nameOrKey, PrimaryKW: kw})
}

// InRoom returns all mobs observed in roomVnum, ordered by SeenCount desc then Name asc.
func (r *Registry) InRoom(roomVnum string) []Mob {
	roomVnum = strings.TrimSpace(roomVnum)
	if roomVnum == "" {
		return nil
	}
	r.mu.RLock()
	var out []Mob
	for _, m := range r.mobs {
		if _, ok := m.Rooms[roomVnum]; ok {
			out = append(out, cloneMob(m))
		}
	}
	r.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		si := out[i].Rooms[roomVnum].SeenCount
		sj := out[j].Rooms[roomVnum].SeenCount
		if si != sj {
			return si > sj
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// InArea returns all mobs observed in areaName (case-insensitive substring or exact match).
func (r *Registry) InArea(areaName string, limit int) []Mob {
	q := strings.ToLower(strings.TrimSpace(areaName))
	if q == "" {
		return nil
	}
	if limit <= 0 {
		limit = 50
	}
	r.mu.RLock()
	var out []Mob
	for _, m := range r.mobs {
		matched := false
		for _, rs := range m.Rooms {
			la := strings.ToLower(rs.AreaName)
			if la == q || strings.Contains(la, q) {
				matched = true
				break
			}
		}
		if matched {
			out = append(out, cloneMob(m))
		}
	}
	r.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kills != out[j].Kills {
			return out[i].Kills > out[j].Kills
		}
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Search filters mobs by optional substring query (matching name, key, keywords, tags, notes, areas)
// and optional exact tag filter.
func (r *Registry) Search(query, tag string, limit int) []Mob {
	q := strings.ToLower(strings.TrimSpace(query))
	t := strings.ToLower(strings.TrimSpace(tag))
	if limit <= 0 {
		limit = 30
	}

	r.mu.RLock()
	var out []Mob
	for _, m := range r.mobs {
		if t != "" && !hasTag(m.Tags, t) {
			continue
		}
		if q != "" && !mobMatchesQuery(m, q) {
			continue
		}
		out = append(out, cloneMob(m))
	}
	r.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		// Exact key/name prefix matches rank first when a query is present.
		if q != "" {
			pi := strings.HasPrefix(out[i].Key, q)
			pj := strings.HasPrefix(out[j].Key, q)
			if pi != pj {
				return pi
			}
		}
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Delete removes a mob and its room sightings from memory and SQLite.
func (r *Registry) Delete(nameOrKey string) bool {
	key := NormalizeKey(nameOrKey)
	if key == "" {
		return false
	}
	r.mu.Lock()
	_, ok := r.mobs[key]
	if ok {
		delete(r.mobs, key)
	}
	r.mu.Unlock()
	if !ok {
		return false
	}
	if r.db != nil {
		_, _ = r.db.Exec(`DELETE FROM mob_rooms WHERE mud = ? AND mob_key = ?`, r.mud, key)
		_, _ = r.db.Exec(`DELETE FROM mobs WHERE mud = ? AND mob_key = ?`, r.mud, key)
	}
	return true
}

// Stats returns a lightweight summary (total mobs, sightings, tag counts).
func (r *Registry) Stats() (totalMobs int, totalSightings int, tagCounts map[string]int) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	totalMobs = len(r.mobs)
	tagCounts = make(map[string]int)
	for _, m := range r.mobs {
		totalSightings += len(m.Rooms)
		for _, t := range m.Tags {
			tagCounts[t]++
		}
	}
	return totalMobs, totalSightings, tagCounts
}

func (r *Registry) persistMob(m Mob, room *RoomSighting) {
	if r.db == nil {
		return
	}
	kwJSON, _ := json.Marshal(nonNilSlice(m.Keywords))
	tagJSON, _ := json.Marshal(nonNilSlice(m.Tags))
	metaJSON := "{}"
	if len(m.Metadata) > 0 {
		if b, err := json.Marshal(m.Metadata); err == nil {
			metaJSON = string(b)
		}
	}
	_, _ = r.db.Exec(`
		INSERT INTO mobs(mud, mob_key, name, keywords_json, tags_json, kills, deaths_to, notes, metadata_json, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(mud, mob_key) DO UPDATE SET
			name=excluded.name,
			keywords_json=excluded.keywords_json,
			tags_json=excluded.tags_json,
			kills=excluded.kills,
			deaths_to=excluded.deaths_to,
			notes=excluded.notes,
			metadata_json=excluded.metadata_json,
			first_seen=CASE WHEN mobs.first_seen > 0 AND mobs.first_seen < excluded.first_seen THEN mobs.first_seen ELSE excluded.first_seen END,
			last_seen=excluded.last_seen
	`, r.mud, m.Key, m.Name, string(kwJSON), string(tagJSON), m.Kills, m.DeathsTo, m.Notes, metaJSON, m.FirstSeen, m.LastSeen)

	if room != nil {
		rmJSON := "{}"
		if len(room.Metadata) > 0 {
			if b, err := json.Marshal(room.Metadata); err == nil {
				rmJSON = string(b)
			}
		}
		_, _ = r.db.Exec(`
			INSERT INTO mob_rooms(mud, mob_key, room_vnum, area_name, seen_count, last_seen, metadata_json)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(mud, mob_key, room_vnum) DO UPDATE SET
				area_name=CASE WHEN excluded.area_name != '' THEN excluded.area_name ELSE mob_rooms.area_name END,
				seen_count=excluded.seen_count,
				last_seen=excluded.last_seen,
				metadata_json=excluded.metadata_json
		`, r.mud, m.Key, room.RoomVnum, room.AreaName, room.SeenCount, room.LastSeen, rmJSON)
	}
}

func mobMatchesQuery(m *Mob, q string) bool {
	if strings.Contains(m.Key, q) || strings.Contains(strings.ToLower(m.Name), q) || strings.Contains(strings.ToLower(m.Notes), q) {
		return true
	}
	for _, kw := range m.Keywords {
		if strings.Contains(strings.ToLower(kw), q) {
			return true
		}
	}
	for _, t := range m.Tags {
		if strings.Contains(t, q) {
			return true
		}
	}
	for _, rs := range m.Rooms {
		if strings.Contains(strings.ToLower(rs.AreaName), q) || rs.RoomVnum == q {
			return true
		}
	}
	return false
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func appendUniqueCI(slice []string, val string) []string {
	lv := strings.ToLower(val)
	for _, s := range slice {
		if strings.ToLower(s) == lv {
			return slice
		}
	}
	return append(slice, val)
}

func prependUniqueCI(slice []string, val string) []string {
	lv := strings.ToLower(val)
	out := make([]string, 0, len(slice)+1)
	out = append(out, val)
	for _, s := range slice {
		if strings.ToLower(s) != lv {
			out = append(out, s)
		}
	}
	return out
}

func appendUniqueLower(slice []string, val string) []string {
	lv := strings.ToLower(strings.TrimSpace(val))
	if lv == "" {
		return slice
	}
	for _, s := range slice {
		if s == lv {
			return slice
		}
	}
	return append(slice, lv)
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func cloneMob(m *Mob) Mob {
	cp := *m
	if m.Keywords != nil {
		cp.Keywords = append([]string(nil), m.Keywords...)
	}
	if m.Tags != nil {
		cp.Tags = append([]string(nil), m.Tags...)
	}
	if m.Metadata != nil {
		cp.Metadata = cloneMap(m.Metadata)
	}
	if m.Rooms != nil {
		cp.Rooms = make(map[string]RoomSighting, len(m.Rooms))
		for k, v := range m.Rooms {
			cp.Rooms[k] = cloneSighting(v)
		}
	}
	return cp
}

func cloneSighting(rs RoomSighting) RoomSighting {
	cp := rs
	if rs.Metadata != nil {
		cp.Metadata = cloneMap(rs.Metadata)
	}
	return cp
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		return cloneMap(tv)
	case []any:
		cp := make([]any, len(tv))
		for i, item := range tv {
			cp[i] = cloneValue(item)
		}
		return cp
	default:
		return v
	}
}

// mergeMapInto recursively merges src into dst. Nil values in src delete keys from dst.
func mergeMapInto(dst, src map[string]any) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if sm, ok := v.(map[string]any); ok {
			if dm, ok2 := dst[k].(map[string]any); ok2 {
				mergeMapInto(dm, sm)
				continue
			}
			dst[k] = cloneMap(sm)
			continue
		}
		dst[k] = cloneValue(v)
	}
}
