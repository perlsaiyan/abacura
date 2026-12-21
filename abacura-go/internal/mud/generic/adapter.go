package generic

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
)

func init() {
	mud.Register("generic", func() mud.Adapter {
		return New()
	})
}

type msdpRoomDraft struct {
	hasArea  bool
	area     string
	hasName  bool
	name     string
	hasExits bool
	exits    map[string]string
}

// Adapter provides MUD-agnostic support for standard GMCP (Char.Vitals, Char.Status, Room.Info)
// and common MSDP variables (HEALTH, HEALTH_MAX, MANA, MANA_MAX, ROOM_NAME, ROOM_VNUM, etc.).
type Adapter struct {
	mu        sync.RWMutex
	vitals    mud.GenericVitals
	api       mud.SessionAPI
	exits     map[string]string
	hasGMCP   bool
	msdpDraft msdpRoomDraft
}

func New() *Adapter {
	return &Adapter{
		vitals: mud.GenericVitals{
			Extra: make(map[string]string),
		},
		exits: make(map[string]string),
	}
}

func (a *Adapter) Name() string { return "generic" }

func (a *Adapter) InitSession(api mud.SessionAPI) {
	a.mu.Lock()
	a.api = api
	a.mu.Unlock()
}

func (a *Adapter) OnLine(raw, stripped string)   {}
func (a *Adapter) OnPrompt(raw, stripped string) {}

func (a *Adapter) OnGMCP(pkg string, _ json.RawMessage, decoded any) {
	m, ok := decoded.(map[string]any)
	if !ok {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	switch strings.ToLower(pkg) {
	case "char.vitals":
		if v, ok := asInt(m, "hp", "health"); ok {
			a.vitals.HP = v
		}
		if v, ok := asInt(m, "maxhp", "hpmax", "max_hp", "health_max"); ok {
			a.vitals.HPMax = v
		}
		if v, ok := asInt(m, "mp", "mana"); ok {
			a.vitals.MP = v
		}
		if v, ok := asInt(m, "maxmp", "mpmax", "max_mp", "mana_max", "maxmana"); ok {
			a.vitals.MPMax = v
		}
		if v, ok := asInt(m, "mv", "sp", "stamina", "moves"); ok {
			a.vitals.SP = v
		}
		if v, ok := asInt(m, "maxmv", "maxsp", "spmax", "stamina_max", "maxstamina", "max_moves"); ok {
			a.vitals.SPMax = v
		}
	case "char.name":
		if s, ok := asString(m, "name"); ok {
			a.vitals.Name = s
		}
	case "char.base", "char.status":
		if s, ok := asString(m, "name"); ok {
			a.vitals.Name = s
		}
		if s, ok := asString(m, "class"); ok {
			a.vitals.Class = s
		}
		if v, ok := asInt(m, "level"); ok {
			a.vitals.Level = v
		}
		if v, ok := asInt64(m, "xp", "experience"); ok {
			a.vitals.XP = v
		}
		if v, ok := asInt64(m, "tnl", "experience_tnl"); ok {
			a.vitals.XPTNL = v
		}
		if v, ok := asInt64(m, "gold"); ok {
			a.vitals.Gold = v
		}
	case "room.info":
		a.hasGMCP = true
		a.msdpDraft = msdpRoomDraft{}
		if s, ok := asString(m, "name"); ok {
			a.vitals.RoomName = s
		}
		if s, ok := asString(m, "num", "vnum", "id"); ok {
			a.vitals.RoomVnum = s
		}
		if s, ok := asString(m, "area", "zone"); ok {
			a.vitals.AreaName = s
		}
		if s, ok := asString(m, "terrain"); ok {
			a.vitals.Extra["terrain"] = s
		}
		if exMap, ok := m["exits"].(map[string]any); ok {
			exits := make(map[string]string, len(exMap))
			for d, v := range exMap {
				exits[d] = fmt.Sprint(v)
			}
			a.exits = exits
		}
		a.syncRoomToAtlasLocked()
	}
}

func (a *Adapter) OnMSDP(variable string, value any) {
	s := fmt.Sprint(value)
	a.mu.Lock()
	defer a.mu.Unlock()

	switch strings.ToUpper(variable) {
	case "CHARACTER_NAME":
		a.vitals.Name = s
	case "CLASS":
		a.vitals.Class = s
	case "LEVEL":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.Level = n
		}
	case "HEALTH":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.HP = n
		}
	case "HEALTH_MAX":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.HPMax = n
		}
	case "MANA":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.MP = n
		}
	case "MANA_MAX":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.MPMax = n
		}
	case "STAMINA", "MOVEMENT":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.SP = n
		}
	case "STAMINA_MAX", "MOVEMENT_MAX":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.SPMax = n
		}
	case "EXPERIENCE":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			a.vitals.XP = n
		}
	case "EXPERIENCE_TNL":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			a.vitals.XPTNL = n
		}
	case "GOLD":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			a.vitals.Gold = n
		}
	case "ROOM_NAME":
		if a.hasGMCP {
			return
		}
		a.msdpDraft.hasName = true
		a.msdpDraft.name = s
	case "ROOM_VNUM":
		if a.hasGMCP {
			return
		}
		a.vitals.RoomVnum = s
		if a.msdpDraft.hasArea {
			a.vitals.AreaName = a.msdpDraft.area
		}
		if a.msdpDraft.hasName {
			a.vitals.RoomName = a.msdpDraft.name
		}
		if a.msdpDraft.hasExits {
			a.exits = a.msdpDraft.exits
		}
		a.msdpDraft = msdpRoomDraft{}
		a.syncRoomToAtlasLocked()
	case "AREA_NAME":
		if a.hasGMCP {
			return
		}
		a.msdpDraft.hasArea = true
		a.msdpDraft.area = s
	case "ROOM_EXITS":
		if a.hasGMCP {
			return
		}
		// Buffer alphabetical MSDP exits until ROOM_VNUM arrives.
		if tbl, ok := value.(map[string]any); ok {
			ex := make(map[string]string, len(tbl))
			for k, v := range tbl {
				ex[k] = fmt.Sprint(v)
			}
			a.msdpDraft.hasExits = true
			a.msdpDraft.exits = ex
		}
	case "OPPONENT_NAME":
		a.vitals.Opponent = s
		a.vitals.InCombat = s != ""
	case "OPPONENT_HEALTH":
		if n, err := strconv.Atoi(s); err == nil {
			a.vitals.OpponentPct = n
		}
	}
}

func (a *Adapter) Vitals() mud.GenericVitals {
	a.mu.RLock()
	defer a.mu.RUnlock()
	v := a.vitals
	if len(a.vitals.Extra) > 0 {
		v.Extra = make(map[string]string, len(a.vitals.Extra))
		for k, val := range a.vitals.Extra {
			v.Extra[k] = val
		}
	}
	return v
}

func (a *Adapter) syncRoomToAtlasLocked() {
	if a.api == nil || a.vitals.RoomVnum == "" || a.vitals.RoomVnum == "?" {
		return
	}
	w := a.api.World()
	if w == nil {
		return
	}
	r, exists := w.GetRoom(a.vitals.RoomVnum)
	if !exists {
		r = atlas.Room{
			MUD:   w.MUDName(),
			Vnum:  a.vitals.RoomVnum,
			Exits: make(map[string]atlas.Exit),
		}
	}
	if a.vitals.RoomName != "" {
		r.Name = a.vitals.RoomName
	}
	if a.vitals.AreaName != "" {
		r.AreaName = a.vitals.AreaName
	}
	if t := a.vitals.Extra["terrain"]; t != "" {
		r.Terrain = t
	}
	for dir, toVal := range a.exits {
		if toVal == "" || toVal == "?" {
			continue
		}
		ex := r.Exits[dir]
		ex.FromVnum = r.Vnum
		ex.Direction = dir
		if toVal == "L" {
			ex.Locks = true
			ex.Closes = true
		} else if toVal == "C" {
			ex.Closes = true
		} else {
			ex.ToVnum = toVal
		}
		r.Exits[dir] = ex
	}
	w.UpsertRoom(r)
}

func asInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			switch tv := raw.(type) {
			case float64:
				return int(tv), true
			case int:
				return tv, true
			case string:
				if n, err := strconv.Atoi(tv); err == nil {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func asInt64(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			switch tv := raw.(type) {
			case float64:
				return int64(tv), true
			case int64:
				return tv, true
			case string:
				if n, err := strconv.ParseInt(tv, 10, 64); err == nil {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func asString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok && raw != nil {
			return fmt.Sprint(raw), true
		}
	}
	return "", false
}
