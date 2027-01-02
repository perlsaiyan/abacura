package kallisti

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	glua "github.com/yuin/gopher-lua"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
)

func init() {
	mud.Register("kallisti", func() mud.Adapter {
		return New()
	})
}

// GroupMember represents one member in Kallisti's MSDP/GMCP group list.
type GroupMember struct {
	Name       string
	Class      string
	Level      int
	Health     int
	Mana       int
	Stamina    int
	Flags      string
	IsLeader   bool
	WithLeader bool
}

// MetaPoolQuote holds one HMS pool entry from GMCP Char.Meta.
type MetaPoolQuote struct {
	XP      int64
	Gold    int64
	GainMin int
	GainMax int
}

// MetaStatQuote holds one stat entry from GMCP Char.Meta.
type MetaStatQuote struct {
	XP      int64
	Gold    int64
	Current int
	Max     int
	QPoints int
}

// MetaInfo holds the latest live Meta Shop quote snapshot from GMCP Char.Meta.
type MetaInfo struct {
	HasData         bool
	MinLevel        int
	PoolsBlocked    bool
	MaxStatSessions int
	HP              MetaPoolQuote
	MP              MetaPoolQuote
	SP              MetaPoolQuote
	Stats           map[string]MetaStatQuote
}

// State unifies Legends of Kallisti GMCP and MSDP telemetry into one typed structure.
type State struct {
	Name            string
	Race            string
	Class           string
	Level           int
	Remorts         int
	LapsInClass     int
	Alignment       int
	Position        string
	Stance          string
	ShapechangeForm string
	Breathweapon    string
	Str, Int, Wis   int
	Dex, Con, Luk   int
	AC              int
	Damroll         int
	Hitroll         int
	Wimpy           int
	Hunger, Thirst  int
	HP, HPMax       int
	MP, MPMax       int
	SP, SPMax       int
	XP, XPTNL       int64
	HeroPts         int64
	HeroTNL         int64
	Gold, BankGold  int64
	QPoints, QBank  int64
	SkillPts        int
	ProfPts         int
	HasSkillPts     bool
	HasProfPts      bool
	CarryItems      int
	CarryMaxItems   int
	CarryWeight     int
	CarryMaxWeight  int
	HasCarry        bool
	Wield, Hold     string
	Shield, Quick   string
	MountName       string
	MountHP         int
	MountHPMax      int
	MountSP         int
	MountSPMax      int
	Opponent        string
	OpponentLevel   int
	OpponentNum     int
	OpponentHP      int
	OpponentHPMax   int
	OpponentSP      int
	OpponentSPMax   int
	RoomVnum        string
	RoomName        string
	RoomTerrain     string
	AreaName        string
	RoomExits       map[string]string
	Affects         map[string]string
	GroupLevel      int
	Group           []GroupMember
	Meta            MetaInfo
	WornItems       []map[string]any
	MudQueue        int
}

// msdpRoomDraft buffers alphabetical MSDP room variables until ROOM_VNUM arrives so
// partial MSDP updates never corrupt the previously visited room.
type msdpRoomDraft struct {
	hasArea    bool
	area       string
	hasName    bool
	name       string
	hasTerrain bool
	terrain    string
	hasExits   bool
	exits      map[string]string
}

// AccountChar represents a character entry parsed from Kallisti's account switch menu.
type AccountChar struct {
	Number    int
	Name      string
	Level     int
	Vitals    string
	RaceClass string
	Group     string
}

// travelProgress tracks an active `#goto` / speedwalk route for sidebar progress bars & events.
type travelProgress struct {
	active     bool
	destVnum   string
	destName   string
	totalSteps int
	step       int
	startedAt  time.Time
}

// sellTracker pairs optional haggle & shopkeeper tell lines with `"<keeper> now has <item>."`
type sellTracker struct {
	pendingHaggle int64
	haggleAt      time.Time
	pendingGold   int64
	goldAt        time.Time
	totalSells    int
	totalGold     int64
	totalHaggle   int64
}

// Adapter implements mud.Adapter, mud.WorldConfigurer, mud.Initializable, and mud.PanelRenderer
// for Legends of Kallisti — completely swappable via `mud = "kallisti"` in config.
type Adapter struct {
	mu             sync.RWMutex
	state          State
	hasGMCP        bool
	msdpDraft      msdpRoomDraft
	pendingFlags   map[string]map[string]bool
	wild           WildernessGrid
	vmap           *VirtualMapper
	wmap           *WildernessRadarParser
	comms          *CommsRouter
	watcher        RoomWatcher
	odometer       *Odometer
	travel         travelProgress
	sells          sellTracker
	api            mud.SessionAPI
	atMenu         bool
	enteredOnce    bool
	reconnectChar  string
	accountName    string
	activeMenuChar string
	pendingSwitch  string
	holdAtMenu     bool
	scanningChars  bool
	accountChars   []AccountChar
	lastMetaReqAt  time.Time
	lastPortalCmd    string
	lastPortalFrom   string
	lastPortalAt     time.Time
	lastCardinalDir  string
	lastCardinalFrom string
	lastCardinalAt   time.Time
}

func New() *Adapter {
	return &Adapter{
		state: State{
			Position:  "Standing",
			RoomExits: make(map[string]string),
			Affects:   make(map[string]string),
		},
		pendingFlags: make(map[string]map[string]bool),
		vmap:         newVirtualMapper(),
		wmap:         newWildernessRadarParser(),
		comms:        NewCommsRouter(),
		odometer:     NewOdometer(),
	}
}

func (a *Adapter) Name() string { return "kallisti" }

// RegisterLua exposes Kallisti's live `room` (RoomWatcher) and `odometer` globals to Lua scripts and `##` REPL.
func (a *Adapter) RegisterLua(L *glua.LState) {
	roomTbl := L.NewTable()
	roomTbl.RawSetString("vnum", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().RoomVnum))
		return 1
	}))
	roomTbl.RawSetString("name", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().RoomName))
		return 1
	}))
	roomTbl.RawSetString("area", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().AreaName))
		return 1
	}))
	roomTbl.RawSetString("mobs", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		mobs := append([]ScannedEntity(nil), a.watcher.LastRoom().Mobs...)
		a.mu.RUnlock()
		L.Push(entitiesToLua(L, mobs))
		return 1
	}))
	roomTbl.RawSetString("players", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		pcs := append([]ScannedEntity(nil), a.watcher.LastRoom().Players...)
		a.mu.RUnlock()
		L.Push(entitiesToLua(L, pcs))
		return 1
	}))
	roomTbl.RawSetString("items", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		items := append([]ScannedEntity(nil), a.watcher.LastRoom().Items...)
		a.mu.RUnlock()
		L.Push(entitiesToLua(L, items))
		return 1
	}))
	roomTbl.RawSetString("corpses", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		corpses := append([]ScannedEntity(nil), a.watcher.LastRoom().Corpses...)
		a.mu.RUnlock()
		L.Push(entitiesToLua(L, corpses))
		return 1
	}))
	roomTbl.RawSetString("tracks", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		t := a.watcher.LastRoom().HuntTracks
		a.mu.RUnlock()
		L.Push(glua.LString(t))
		return 1
	}))
	roomTbl.RawSetString("blood", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		b := a.watcher.LastRoom().BloodTrail
		a.mu.RUnlock()
		L.Push(glua.LString(b))
		return 1
	}))
	roomTbl.RawSetString("no_magic", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		vnum := a.state.RoomVnum
		roomName := strings.TrimSpace(a.state.RoomName)
		sr := a.watcher.LastRoom()
		api := a.api
		a.mu.RUnlock()
		// When RoomWatcher parsed a fresh authoritative header for the current room, trust its live
		// NoMagic flag directly so a stale Atlas flag can never falsely disable spellcasting/healing.
		if sr.HasHeader && sr.Name != "" && roomName != "" && strings.EqualFold(strings.TrimSpace(sr.Name), roomName) {
			L.Push(glua.LBool(sr.Flags["NoMagic"]))
			return 1
		}
		noMagic := sr.Flags["NoMagic"]
		if !noMagic && api != nil && api.World() != nil && vnum != "" {
			if r, ok := api.World().GetRoom(vnum); ok && r.NoMagic {
				noMagic = true
			}
		}
		L.Push(glua.LBool(noMagic))
		return 1
	}))
	roomTbl.RawSetString("flags", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		vnum := a.state.RoomVnum
		roomName := strings.TrimSpace(a.state.RoomName)
		sr := a.watcher.LastRoom()
		api := a.api
		a.mu.RUnlock()
		tbl := L.NewTable()
		for k, v := range sr.Flags {
			if v {
				tbl.RawSetString(k, glua.LTrue)
			}
		}
		liveHeader := sr.HasHeader && sr.Name != "" && roomName != "" && strings.EqualFold(strings.TrimSpace(sr.Name), roomName)
		if api != nil && api.World() != nil && vnum != "" {
			if r, ok := api.World().GetRoom(vnum); ok {
				if !liveHeader {
					if r.NoMagic {
						tbl.RawSetString("NoMagic", glua.LTrue)
					}
					if r.Bank {
						tbl.RawSetString("Bank", glua.LTrue)
					}
					if r.SetRecall {
						tbl.RawSetString("SetRecall", glua.LTrue)
					}
				}
				if r.Peaceful {
					tbl.RawSetString("Peaceful", glua.LTrue)
				}
				if r.Deathtrap {
					tbl.RawSetString("Deathtrap", glua.LTrue)
				}
			}
		}
		L.Push(tbl)
		return 1
	}))
	L.SetGlobal("room", roomTbl)

	wildTbl := L.NewTable()
	wildTbl.RawSetString("loc", L.NewFunction(func(L *glua.LState) int {
		vnum := a.Snapshot().RoomVnum
		ox, oy, ok := a.wild.OrienteeringPoint(vnum)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		tbl := L.NewTable()
		tbl.RawSetString("east", glua.LNumber(ox))
		tbl.RawSetString("north", glua.LNumber(oy))
		tbl.RawSetString("vnum", glua.LString(vnum))
		L.Push(tbl)
		return 1
	}))
	wildTbl.RawSetString("vnum", L.NewFunction(func(L *glua.LState) int {
		east := L.CheckInt(1)
		north := L.CheckInt(2)
		v := a.wild.VnumFromOrienteering(east, north)
		L.Push(glua.LString(v))
		return 1
	}))
	wildTbl.RawSetString("distance", L.NewFunction(func(L *glua.LState) int {
		v1 := L.CheckString(1)
		v2 := L.CheckString(2)
		L.Push(glua.LNumber(a.wild.Distance(v1, v2)))
		return 1
	}))
	L.SetGlobal("wilderness", wildTbl)

	charTbl := L.NewTable()
	charTbl.RawSetString("name", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Name))
		return 1
	}))
	charTbl.RawSetString("class", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Class))
		return 1
	}))
	charTbl.RawSetString("race", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Race))
		return 1
	}))
	charTbl.RawSetString("level", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().Level))
		return 1
	}))
	charTbl.RawSetString("position", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Position))
		return 1
	}))
	charTbl.RawSetString("stance", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Stance))
		return 1
	}))
	charTbl.RawSetString("alignment", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().Alignment))
		return 1
	}))
	charTbl.RawSetString("gold", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().Gold))
		return 1
	}))
	charTbl.RawSetString("bank_gold", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().BankGold))
		return 1
	}))
	charTbl.RawSetString("skill_points", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().SkillPts))
		return 1
	}))
	charTbl.RawSetString("prof_points", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().ProfPts))
		return 1
	}))
	charTbl.RawSetString("mount", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().MountName))
		return 1
	}))
	charTbl.RawSetString("mud_queue", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().MudQueue))
		return 1
	}))
	charTbl.RawSetString("wield", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Wield))
		return 1
	}))
	charTbl.RawSetString("hold", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Hold))
		return 1
	}))
	charTbl.RawSetString("quickdraw", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Quick))
		return 1
	}))
	charTbl.RawSetString("shapechange_form", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().ShapechangeForm))
		return 1
	}))
	charTbl.RawSetString("breathweapon", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Breathweapon))
		return 1
	}))
	charTbl.RawSetString("in_combat", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		L.Push(glua.LBool(st.Opponent != "" || st.OpponentNum > 0))
		return 1
	}))
	charTbl.RawSetString("opponent", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(a.Snapshot().Opponent))
		return 1
	}))
	charTbl.RawSetString("opponent_number", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().OpponentNum))
		return 1
	}))
	charTbl.RawSetString("opponent_level", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(a.Snapshot().OpponentLevel))
		return 1
	}))
	charTbl.RawSetString("opponent_pct", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		if st.OpponentHPMax > 0 {
			L.Push(glua.LNumber((st.OpponentHP * 100) / st.OpponentHPMax))
		} else {
			L.Push(glua.LNumber(st.OpponentHP))
		}
		return 1
	}))
	charTbl.RawSetString("hp", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().HP)); return 1 }))
	charTbl.RawSetString("hp_max", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().HPMax)); return 1 }))
	charTbl.RawSetString("mp", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().MP)); return 1 }))
	charTbl.RawSetString("mp_max", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().MPMax)); return 1 }))
	charTbl.RawSetString("sp", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().SP)); return 1 }))
	charTbl.RawSetString("sp_max", L.NewFunction(func(L *glua.LState) int { L.Push(glua.LNumber(a.Snapshot().SPMax)); return 1 }))
	charTbl.RawSetString("affects", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		tbl := L.NewTable()
		for k, v := range st.Affects {
			tbl.RawSetString(strings.ToLower(strings.TrimSpace(k)), glua.LNumber(parseAffectHours(v)))
		}
		L.Push(tbl)
		return 1
	}))
	charTbl.RawSetString("affect_hours", L.NewFunction(func(L *glua.LState) int {
		query := strings.ToLower(strings.TrimSpace(L.CheckString(1)))
		st := a.Snapshot()
		best := 0
		for k, v := range st.Affects {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == query || strings.HasPrefix(lk, query) || strings.Contains(lk, query) {
				if h := parseAffectHours(v); h > best {
					best = h
				}
			}
		}
		L.Push(glua.LNumber(best))
		return 1
	}))
	charTbl.RawSetString("group_with_me", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		cnt := 0
		for _, gm := range st.Group {
			if gm.WithLeader {
				cnt++
			}
		}
		L.Push(glua.LNumber(cnt))
		return 1
	}))
	charTbl.RawSetString("group", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		tbl := L.NewTable()
		for i, gm := range st.Group {
			row := L.NewTable()
			row.RawSetString("name", glua.LString(gm.Name))
			row.RawSetString("class", glua.LString(gm.Class))
			row.RawSetString("level", glua.LNumber(gm.Level))
			row.RawSetString("hp", glua.LNumber(gm.Health))
			row.RawSetString("mp", glua.LNumber(gm.Mana))
			row.RawSetString("sp", glua.LNumber(gm.Stamina))
			row.RawSetString("flags", glua.LString(gm.Flags))
			row.RawSetString("is_leader", glua.LBool(gm.IsLeader))
			row.RawSetString("with_leader", glua.LBool(gm.WithLeader))
			tbl.RawSetInt(i+1, row)
		}
		L.Push(tbl)
		return 1
	}))
	charTbl.RawSetString("at_menu", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		v := a.atMenu
		a.mu.RUnlock()
		L.Push(glua.LBool(v))
		return 1
	}))
	charTbl.RawSetString("account_chars", L.NewFunction(func(L *glua.LState) int {
		a.mu.RLock()
		chars := append([]AccountChar(nil), a.accountChars...)
		a.mu.RUnlock()
		tbl := L.NewTable()
		for i, c := range chars {
			row := L.NewTable()
			row.RawSetString("number", glua.LNumber(c.Number))
			row.RawSetString("name", glua.LString(c.Name))
			row.RawSetString("level", glua.LNumber(c.Level))
			row.RawSetString("vitals", glua.LString(c.Vitals))
			row.RawSetString("race_class", glua.LString(c.RaceClass))
			row.RawSetString("group", glua.LString(c.Group))
			tbl.RawSetInt(i+1, row)
		}
		L.Push(tbl)
		return 1
	}))
	L.SetGlobal("char", charTbl)

	odoTbl := L.NewTable()
	odoTbl.RawSetString("xp_per_hour", L.NewFunction(func(L *glua.LState) int {
		recent := a.odometer.Recent(1)
		if len(recent) == 0 {
			L.Push(glua.LNumber(0))
			return 1
		}
		L.Push(glua.LNumber(recent[0].XPPerHour()))
		return 1
	}))
	odoTbl.RawSetString("gold_per_hour", L.NewFunction(func(L *glua.LState) int {
		recent := a.odometer.Recent(1)
		if len(recent) == 0 {
			L.Push(glua.LNumber(0))
			return 1
		}
		L.Push(glua.LNumber(recent[0].GoldPerHour()))
		return 1
	}))
	odoTbl.RawSetString("kills_per_hour", L.NewFunction(func(L *glua.LState) int {
		recent := a.odometer.Recent(1)
		if len(recent) == 0 {
			L.Push(glua.LNumber(0))
			return 1
		}
		L.Push(glua.LNumber(recent[0].KillsPerHour()))
		return 1
	}))
	odoTbl.RawSetString("start", L.NewFunction(func(L *glua.LState) int {
		mission := L.CheckString(1)
		st := a.Snapshot()
		a.odometer.Start(mission, st.XP, st.Gold+st.BankGold)
		return 0
	}))
	odoTbl.RawSetString("reset", L.NewFunction(func(L *glua.LState) int {
		st := a.Snapshot()
		a.odometer.Reset(st.AreaName, st.XP, st.Gold+st.BankGold)
		return 0
	}))
	L.SetGlobal("odometer", odoTbl)
}

func entitiesToLua(L *glua.LState, list []ScannedEntity) *glua.LTable {
	tbl := L.NewTable()
	for i, e := range list {
		row := L.NewTable()
		row.RawSetString("name", glua.LString(e.Name))
		row.RawSetString("description", glua.LString(e.Description))
		row.RawSetString("quantity", glua.LNumber(e.Quantity))
		row.RawSetString("has_quest", glua.LBool(e.HasQuest))
		row.RawSetString("fighting", glua.LBool(e.Fighting))
		tbl.RawSetInt(i+1, row)
	}
	return tbl
}

// ConfigureWorld attaches Kallisti's virtual Wilderness exits and Manhattan A* heuristic
// onto the shared generic Atlas without polluting core.
func (a *Adapter) ConfigureWorld(w *atlas.World) {
	if w == nil {
		return
	}
	w.SetDynamicExits(a.wild.VirtualExits)
	w.SetHeuristic(func(fromVnum, toVnum string) float64 {
		return a.wild.Distance(fromVnum, toVnum)
	})
}

// OnDisconnect resets in-game and login-menu flags when the network connection drops so
// auto-login triggers fire cleanly upon auto-reconnect and preserve the last active character.
func (a *Adapter) OnDisconnect() {
	a.mu.Lock()
	if a.state.Name != "" && a.reconnectChar == "" {
		a.reconnectChar = a.state.Name
	}
	a.atMenu = false
	a.enteredOnce = false
	a.scanningChars = false
	a.activeMenuChar = ""
	a.state.RoomVnum = ""
	a.state.RoomName = ""
	a.state.AreaName = ""
	a.state.HPMax = 0
	a.state.Position = ""
	a.state.RoomExits = make(map[string]string)
	a.state.Affects = make(map[string]string)
	a.state.Group = nil
	a.state.Meta = MetaInfo{}
	a.lastMetaReqAt = time.Time{}
	a.state.MountName = ""
	a.state.MountHP = 0
	a.state.MountHPMax = 0
	a.state.MountSP = 0
	a.state.MountSPMax = 0
	a.state.Opponent = ""
	a.state.OpponentLevel = 0
	a.state.OpponentNum = 0
	a.state.OpponentHP = 0
	a.state.WornItems = nil
	a.state.Wield = ""
	a.state.Hold = ""
	a.state.Shield = ""
	a.state.Quick = ""
	a.state.MudQueue = 0
	a.vmap.Reset()
	a.wmap.Reset()
	a.mu.Unlock()
}

// InitSession registers Kallisti commands and triggers on the session.
func (a *Adapter) InitSession(api mud.SessionAPI) {
	a.mu.Lock()
	a.api = api
	if api != nil {
		a.vmap.LoadFromWorld(api.World())
	}
	a.mu.Unlock()

	inGame := func() bool {
		a.mu.RLock()
		menu := a.atMenu
		st := a.state
		a.mu.RUnlock()
		return !menu && st.RoomVnum != "" && st.HPMax > 0
	}

	resetToMenu := func() {
		a.mu.Lock()
		a.atMenu = true
		a.state.RoomVnum = ""
		a.state.RoomName = ""
		a.state.AreaName = ""
		a.state.RoomExits = make(map[string]string)
		a.state.Affects = make(map[string]string)
		a.state.Group = nil
		a.state.Meta = MetaInfo{}
		a.lastMetaReqAt = time.Time{}
		a.state.MountName = ""
		a.state.MountHP = 0
		a.state.MountHPMax = 0
		a.state.MountSP = 0
		a.state.MountSPMax = 0
		a.state.Opponent = ""
		a.state.OpponentLevel = 0
		a.state.OpponentNum = 0
		a.state.OpponentHP = 0
		a.state.WornItems = nil
		a.state.Wield = ""
		a.state.Hold = ""
		a.state.Shield = ""
		a.state.Quick = ""
		a.state.MudQueue = 0
		a.vmap.Reset()
		a.wmap.Reset()
		a.mu.Unlock()
	}

	// Periodically refresh GMCP Char.Meta (every 3 minutes while in-game and L20+)
	// so the left-panel Meta Costs section stays current alongside login & post-meta refreshes.
	if api != nil {
		api.AddTicker(&automation.Ticker{
			Name:     "kallisti_meta_refresh",
			Source:   "kallisti",
			Interval: 3 * time.Minute,
			Callback: func() {
				if inGame() {
					a.requestMetaRefresh(false)
				}
			},
		})
	}

	// Auto-login & account-menu character switcher triggers (guarded by !inGame() so they never
	// fire on in-game text; passwords are sent silently via SendSecret and never echoed or logged).
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_autologin_account",
		Source:  "kallisti",
		Pattern: `^Enter your account name\.`,
		Callback: func(_ *automation.LineContext, _ []string) {
			if inGame() {
				return
			}
			sc := api.SessionConfig()
			loginName := sc.AccountName
			if loginName == "" {
				loginName = sc.CharacterName
			}
			if loginName != "" {
				api.SendRawCommand(loginName)
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_autologin_password",
		Source:  "kallisti",
		Pattern: `^Please enter your account password`,
		Callback: func(_ *automation.LineContext, _ []string) {
			if inGame() {
				return
			}
			sc := api.SessionConfig()
			if pw := resolvePassword(sc.PasswordCmd, sc.PasswordEnv); pw != "" {
				api.SendSecret(pw)
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_learn_door_keyword",
		Source:  "kallisti",
		Pattern: `^The (.+?) (?:to the (north|south|east|west)|(above)|(below)) seems to be closed\.`,
		Callback: func(_ *automation.LineContext, m []string) {
			w := api.World()
			if w == nil || len(m) < 5 {
				return
			}
			kw := atlas.NormalizeDoorKeyword(m[1])
			dir := strings.ToLower(strings.TrimSpace(m[2]))
			if dir == "" && m[3] != "" {
				dir = "up"
			} else if dir == "" && m[4] != "" {
				dir = "down"
			}
			a.mu.RLock()
			cur := a.state.RoomVnum
			a.mu.RUnlock()
			if cur == "" || dir == "" || kw == "" {
				return
			}
			if r, ok := w.GetRoom(cur); ok {
				if ex, okEx := r.Exits[dir]; !okEx || ex.Door != kw {
					w.SetExit(cur, dir, "", kw, "")
					if ex.ToVnum != "" {
						if rev, okRev := reverseDir[dir]; okRev {
							if nbr, hasNbr := w.GetRoom(ex.ToVnum); hasNbr {
								if nbrEx, hasRev := nbr.Exits[rev]; hasRev && nbrEx.Door == "" {
									w.SetExit(ex.ToVnum, rev, "", kw, "")
								}
							}
						}
					}
				}
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_account_header",
		Source:  "kallisti",
		Pattern: `^\s*Account:\s+(\S+)`,
		Callback: func(_ *automation.LineContext, m []string) {
			resetToMenu()
			a.mu.Lock()
			if len(m) > 1 {
				a.accountName = strings.TrimSpace(m[1])
			}
			a.mu.Unlock()
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_active_char",
		Source:  "kallisti",
		Pattern: `^\s*Active Character:\s+(\S+)`,
		Callback: func(_ *automation.LineContext, m []string) {
			a.mu.Lock()
			a.atMenu = true
			if len(m) > 1 {
				a.activeMenuChar = strings.TrimSpace(m[1])
			}
			a.mu.Unlock()
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_char_row",
		Source:  "kallisti",
		Pattern: `^\s*(\d+)\)\s+(\S+)\s+Level\s+(\d+)\s+\(([^)]+)\)\s+(.+?)(?:\s+\{([^}]+)\})?\s*$`,
		Callback: func(_ *automation.LineContext, m []string) {
			if inGame() || len(m) < 6 {
				return
			}
			num, _ := strconv.Atoi(m[1])
			lvl, _ := strconv.Atoi(m[3])
			entry := AccountChar{
				Number:    num,
				Name:      strings.TrimSpace(m[2]),
				Level:     lvl,
				Vitals:    strings.TrimSpace(m[4]),
				RaceClass: strings.TrimSpace(m[5]),
			}
			if len(m) > 6 {
				entry.Group = strings.TrimSpace(m[6])
			}
			a.mu.Lock()
			replaced := false
			for i, existing := range a.accountChars {
				if strings.EqualFold(existing.Name, entry.Name) {
					a.accountChars[i] = entry
					replaced = true
					break
				}
			}
			if !replaced {
				a.accountChars = append(a.accountChars, entry)
			}
			a.mu.Unlock()
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_char_pager",
		Source:  "kallisti",
		Pattern: `\(PAGES LEFT:\s*(\d+)\):`,
		Callback: func(_ *automation.LineContext, _ []string) {
			a.mu.RLock()
			scanning := a.scanningChars
			a.mu.RUnlock()
			if scanning {
				api.SendRawCommand("")
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_char_end",
		Source:  "kallisti",
		Pattern: `^Enter character name or number to activate`,
		Callback: func(_ *automation.LineContext, _ []string) {
			a.mu.Lock()
			scanning := a.scanningChars
			a.scanningChars = false
			cnt := len(a.accountChars)
			pending := a.pendingSwitch
			a.mu.Unlock()
			if scanning {
				api.OutputClient(fmt.Sprintf("# [switch] Cached %d account character(s). Run `#switch list` to view.", cnt))
				if pending != "" {
					api.SendRawCommand(pending)
				} else {
					api.SendRawCommand("")
				}
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_welcome",
		Source:  "kallisti",
		Pattern: `^(?:Welcome to the legendary lands of Kallisti|Reconnecting\.)`,
		Callback: func(_ *automation.LineContext, _ []string) {
			a.mu.Lock()
			a.atMenu = false
			a.enteredOnce = true
			a.reconnectChar = ""
			a.mu.Unlock()
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_menu_select_option",
		Source:  "kallisti",
		Pattern: `^Select an option:`,
		Callback: func(_ *automation.LineContext, _ []string) {
			if inGame() {
				return
			}
			a.mu.Lock()
			a.atMenu = true
			pending := a.pendingSwitch
			active := a.activeMenuChar
			hold := a.holdAtMenu
			enteredOnce := a.enteredOnce
			reconnChar := a.reconnectChar
			a.mu.Unlock()

			if pending != "" {
				if strings.EqualFold(active, pending) {
					a.mu.Lock()
					a.pendingSwitch = ""
					a.mu.Unlock()
					api.OutputClient(fmt.Sprintf("# [switch] Entering realm as %s...", active))
					api.SendRawCommand("1")
				} else {
					api.OutputClient(fmt.Sprintf("# [switch] Switching active character to %s (`3 %s`)...", pending, pending))
					api.SendRawCommand("3 " + pending)
				}
				return
			}
			if hold {
				return
			}
			// Initial login or auto-reconnect enter (before entering game on this connection).
			// Preserves the last active character across disconnects when available.
			if !enteredOnce {
				sc := api.SessionConfig()
				target := reconnChar
				if target == "" {
					target = sc.CharacterName
				}
				if target != "" {
					if active == "" || strings.EqualFold(active, target) {
						api.SendRawCommand("1")
					} else {
						api.SendRawCommand("3 " + target)
					}
				} else if active != "" {
					api.SendRawCommand("1")
				}
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_autologin_character",
		Source:  "kallisti",
		Pattern: `^(?:Please enter the name of the character|Which character|Enter your choice)`,
		Callback: func(_ *automation.LineContext, _ []string) {
			if inGame() {
				return
			}
			a.mu.Lock()
			pending := a.pendingSwitch
			hold := a.holdAtMenu
			enteredOnce := a.enteredOnce
			a.mu.Unlock()

			if pending != "" {
				a.mu.Lock()
				a.pendingSwitch = ""
				a.mu.Unlock()
				api.SendRawCommand(pending)
				return
			}
			if hold || enteredOnce {
				return
			}
			sc := api.SessionConfig()
			if sc.CharacterName != "" {
				api.SendRawCommand(sc.CharacterName)
			}
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_autologin_press_return",
		Source:  "kallisti",
		Pattern: `^\*\*\* PRESS RETURN:|Have fun, and tell a friend about us!`,
		Callback: func(_ *automation.LineContext, _ []string) {
			if inGame() {
				return
			}
			a.mu.RLock()
			menu := a.atMenu
			entered := a.enteredOnce
			a.mu.RUnlock()
			if menu || entered {
				return
			}
			sc := api.SessionConfig()
			if sc.AccountName != "" || sc.CharacterName != "" {
				api.SendSecret("")
			}
		},
	})

	// #switch — fast in-session Kallisti character switcher (`3 <name>` + `1` at account menu)
	api.RegisterCommand(&automation.Command{
		Name:        "switch",
		Description: "Switch Kallisti character in-session: #switch [<name>|menu|list|scan|cancel]",
		Source:      "kallisti",
		Handler: func(args string) error {
			trimmed := strings.TrimSpace(args)
			lower := strings.ToLower(trimmed)

			if lower == "" || lower == "list" {
				a.mu.RLock()
				chars := append([]AccountChar(nil), a.accountChars...)
				acct := a.accountName
				active := a.state.Name
				if active == "" {
					active = a.activeMenuChar
				}
				a.mu.RUnlock()
				if len(chars) == 0 {
					api.OutputClient(fmt.Sprintf("# [switch] Active: %s (Account: %s). No character roster cached yet — use `#switch <name>` directly or `#switch scan` at the account menu.", active, acct))
					return nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "# [switch] Account %s (%d characters, active: %s):\n", acct, len(chars), active)
				for _, c := range chars {
					marker := " "
					if strings.EqualFold(c.Name, active) {
						marker = "*"
					}
					grp := ""
					if c.Group != "" {
						grp = " {" + c.Group + "}"
					}
					fmt.Fprintf(&b, " %s %2d) %-16s L%-3d %-26s%s\n", marker, c.Number, c.Name, c.Level, c.RaceClass, grp)
				}
				b.WriteString("  Use `#switch <name>` to rent & switch characters.")
				api.OutputClient(b.String())
				return nil
			}

			if lower == "cancel" {
				a.mu.Lock()
				a.pendingSwitch = ""
				a.holdAtMenu = false
				a.scanningChars = false
				a.mu.Unlock()
				api.OutputClient("# [switch] Cancelled pending character switch.")
				return nil
			}

			if lower == "scan" {
				a.mu.Lock()
				menu := a.atMenu
				if menu {
					a.scanningChars = true
					a.accountChars = nil
				}
				a.mu.Unlock()
				if !menu {
					api.OutputClient("# [switch] Go to the account menu first (`#switch menu`), then run `#switch scan`.")
					return nil
				}
				api.OutputClient("# [switch] Scanning all account character pages...")
				api.SendRawCommand("3")
				return nil
			}

			if lower == "menu" {
				a.mu.Lock()
				a.pendingSwitch = ""
				a.holdAtMenu = true
				menu := a.atMenu
				a.mu.Unlock()
				if menu {
					api.OutputClient("# [switch] Already at account menu (auto-login paused).")
					return nil
				}
				api.OutputClient("# [switch] Renting to account menu...")
				api.SendRawCommand("rent")
				return nil
			}

			// Target character name
			target := strings.Fields(trimmed)[0]
			a.mu.Lock()
			menu := a.atMenu
			active := a.activeMenuChar
			a.pendingSwitch = target
			a.holdAtMenu = false
			a.mu.Unlock()

			if menu {
				if strings.EqualFold(active, target) {
					a.mu.Lock()
					a.pendingSwitch = ""
					a.mu.Unlock()
					api.OutputClient(fmt.Sprintf("# [switch] Entering realm as %s...", active))
					api.SendRawCommand("1")
				} else {
					api.OutputClient(fmt.Sprintf("# [switch] Switching to %s (`3 %s`)...", target, target))
					api.SendRawCommand("3 " + target)
				}
				return nil
			}

			api.OutputClient(fmt.Sprintf("# [switch] Target set to %s — sending `rent` (will run `3 %s` + `1` at menu)...", target, target))
			api.SendRawCommand("rent")
			return nil
		},
	})

	// Kill tracking triggers for Odometer.
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_kill_xp",
		Source:  "kallisti",
		Pattern: `^You receive your reward for the kill, (\d+) experience points( plus (\d+) bonus experience for a rare kill)?\.`,
		Callback: func(_ *automation.LineContext, m []string) {
			rare := len(m) > 2 && strings.TrimSpace(m[2]) != ""
			a.odometer.RecordKill(rare)
		},
	})
	_, _ = api.AddTrigger(&automation.Trigger{
		Name:    "kallisti_kill_reduced",
		Source:  "kallisti",
		Pattern: `^You receive a reduced reward for a frequent kill, only (\d+) experience points\.`,
		Callback: func(_ *automation.LineContext, _ []string) {
			a.odometer.RecordKill(false)
		},
	})

	// #room — inspect or flag current/target room
	api.RegisterCommand(&automation.Command{
		Name:        "room",
		Description: "Inspect room in Atlas: #room [vnum|search <text>]",
		Source:      "kallisti",
		Handler: func(args string) error {
			w := api.World()
			if w == nil {
				return fmt.Errorf("atlas not initialized")
			}
			trimmed := strings.TrimSpace(args)
			if strings.HasPrefix(trimmed, "search ") {
				q := strings.TrimSpace(strings.TrimPrefix(trimmed, "search "))
				matches := w.SearchRooms(q, 20)
				if len(matches) == 0 {
					api.OutputClient("# No matching rooms found.")
					return nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "Rooms matching %q (%d):\n", q, len(matches))
				for _, r := range matches {
					fmt.Fprintf(&b, "  [%s] %s (%s - %s)\n", r.Vnum, r.Name, r.AreaName, r.Terrain)
				}
				api.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}
			vnum := trimmed
			if vnum == "" {
				vnum = a.Vitals().RoomVnum
			} else if resolved, ok := w.ResolveDestination(vnum); ok {
				vnum = resolved
			}
			r, ok := w.GetRoom(vnum)
			if !ok {
				return fmt.Errorf("unknown room %q (atlas has %d rooms)", vnum, w.RoomCount())
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Room [%s] %s\n", r.Vnum, r.Name)
			fmt.Fprintf(&b, "  Area: %s | Terrain: %s\n", r.AreaName, r.Terrain)
			if ox, oy, ok := a.wild.OrienteeringPoint(r.Vnum); ok {
				fmt.Fprintf(&b, "  Wilderness: (%d, %d)\n", ox, oy)
			}
			var exitNames []string
			for d := range r.Exits {
				exitNames = append(exitNames, d)
			}
			sort.Strings(exitNames)
			b.WriteString("  Exits:\n")
			for _, d := range exitNames {
				ex := r.Exits[d]
				fmt.Fprintf(&b, "    %-8s -> %-6s door=%q cmds=%q locks=%v\n", d, ex.ToVnum, ex.Door, ex.Commands, ex.Locks)
			}
			api.OutputClient(strings.TrimRight(b.String(), "\n"))
			return nil
		},
	})

	// #travel / #goto — Dijkstra/A* pathfinder + optional auto-walk via TaskQueue
	travelHandler := func(args string) error {
		w := api.World()
		if w == nil {
			return fmt.Errorf("atlas not initialized")
		}
		fields := strings.Fields(args)
		if len(fields) == 0 {
			return fmt.Errorf("usage: #travel <vnum|location> [go]")
		}
		destVnum, ok := w.ResolveDestination(fields[0])
		if !ok {
			return fmt.Errorf("unknown destination %q", fields[0])
		}
		st := a.Snapshot()
		if st.RoomVnum == "" {
			return fmt.Errorf("current room vnum unknown (waiting for GMCP/MSDP)")
		}
		t0 := time.Now()
		path, found := w.FindPath(st.RoomVnum, destVnum, atlas.PathOptions{
			CharLevel: st.Level,
		})
		dur := time.Since(t0)
		if !found {
			return fmt.Errorf("no path from %s to %s", st.RoomVnum, destVnum)
		}
		api.OutputClient(fmt.Sprintf("# Path [%s -> %s %q]: %d steps, cost=%.1f (%d nodes in %s)\n  %s",
			st.RoomVnum, destVnum, path.Destination.Name, len(path.Steps), path.TotalCost, path.NodesVisited, dur.Round(time.Microsecond), path.Simplified()))

		if len(fields) >= 2 && strings.EqualFold(fields[1], "go") {
			cmds := path.Commands()
			destName := path.Destination.Name
			if destName == "" {
				destName = destVnum
			}
			a.mu.Lock()
			a.travel = travelProgress{
				active:     true,
				destVnum:   destVnum,
				destName:   destName,
				totalSteps: len(path.Steps),
				step:       0,
				startedAt:  time.Now(),
			}
			a.mu.Unlock()
			api.DispatchEvent("travel.start", map[string]any{
				"dest_vnum": destVnum,
				"dest_name": destName,
				"steps":     len(path.Steps),
				"commands":  len(cmds),
			})
			for _, cmd := range cmds {
				api.EnqueueTask(automation.Task{
					Cmd:      cmd,
					Queue:    "move",
					Duration: 150 * time.Millisecond,
					Tag:      "travel",
				})
			}
			api.OutputClient(fmt.Sprintf("# Queued %d movement command(s) in [move] queue.", len(cmds)))
		}
		return nil
	}
	api.RegisterCommand(&automation.Command{
		Name:        "travel",
		Description: "Find or walk path: #travel <vnum|location> [go] | #travel stop",
		Source:      "kallisti",
		Handler: func(args string) error {
			if strings.EqualFold(strings.TrimSpace(args), "stop") {
				api.FlushQueue("move")
				a.finishTravel(false, "cancelled")
				api.OutputClient("# Travel cancelled.")
				return nil
			}
			return travelHandler(args)
		},
	})
	api.RegisterCommand(&automation.Command{
		Name:        "goto",
		Description: "Alias for #travel <vnum|location> go (or `#goto stop`)",
		Source:      "kallisti",
		Handler: func(args string) error {
			trimmed := strings.TrimSpace(args)
			if trimmed == "" {
				return fmt.Errorf("usage: #goto <vnum|location> | #goto stop")
			}
			if strings.EqualFold(trimmed, "stop") {
				api.FlushQueue("move")
				a.finishTravel(false, "cancelled")
				api.OutputClient("# Travel cancelled.")
				return nil
			}
			return travelHandler(trimmed + " go")
		},
	})

	// #wildloc — show shareable Wilderness orienteering coordinates + bearing to Gummton Outpost
	api.RegisterCommand(&automation.Command{
		Name:        "wildloc",
		Description: "Show current Wilderness orienteering coordinates (E, N) & bearing to Gummton Outpost",
		Source:      "kallisti",
		Handler: func(_ string) error {
			st := a.Snapshot()
			ox, oy, ok := a.wild.OrienteeringPoint(st.RoomVnum)
			if !ok {
				api.OutputClient(fmt.Sprintf("# [wild] Not in The Wilderness (current room: [%s] %s).", st.RoomVnum, st.RoomName))
				return nil
			}
			gOx, gOy, _ := a.wild.OrienteeringPoint(WildernessGummtonOutsideVnum)
			dist := int(a.wild.Distance(st.RoomVnum, WildernessGummtonOutsideVnum))
			dx, dy := gOx-ox, gOy-oy
			var dirs []string
			if dy > 0 {
				dirs = append(dirs, fmt.Sprintf("%dN", dy))
			} else if dy < 0 {
				dirs = append(dirs, fmt.Sprintf("%dS", -dy))
			}
			if dx > 0 {
				dirs = append(dirs, fmt.Sprintf("%dE", dx))
			} else if dx < 0 {
				dirs = append(dirs, fmt.Sprintf("%dW", -dx))
			}
			bearing := "here!"
			if len(dirs) > 0 {
				bearing = strings.Join(dirs, " ")
			}
			api.OutputClient(fmt.Sprintf("# [wild] Location: (%dE, %dN) | Vnum: [%s] | Terrain: %s\n  Gummton Outpost [%s] (%dE, %dN): %d tiles (%s)\n  Share with friends: `#wildgoto %d %d`",
				ox, oy, st.RoomVnum, st.RoomTerrain, WildernessGummtonOutsideVnum, gOx, gOy, dist, bearing, ox, oy))
			return nil
		},
	})

	// #wildgoto — coordinate-based Wilderness A* travel & Gummton Outpost / CR helper
	api.RegisterCommand(&automation.Command{
		Name:        "wildgoto",
		Description: "Route in The Wilderness: #wildgoto <E> <N> | <E>,<N> | outpost | cr | stop [--water]",
		Source:      "kallisti",
		Handler: func(args string) error {
			w := api.World()
			if w == nil {
				return fmt.Errorf("atlas not initialized")
			}
			raw := strings.TrimSpace(args)
			if raw == "" {
				return fmt.Errorf("usage: #wildgoto <E> <N> | <E>,<N> | outpost | cr | stop [--water]")
			}
			fields := strings.Fields(raw)
			first := strings.ToLower(fields[0])
			if first == "stop" || first == "cancel" {
				n := api.FlushQueue("move")
				api.OutputClient(fmt.Sprintf("# [wildgoto] Stopped — flushed %d queued move(s).", n))
				return nil
			}
			if first == "cr" {
				st := a.Snapshot()
				gOx, gOy, _ := a.wild.OrienteeringPoint(WildernessGummtonOutsideVnum)
				var b strings.Builder
				b.WriteString("# [wildgoto] Wilderness Corpse Recovery (CR) Guide:\n")
				b.WriteString("  - Dying in The Wilderness respawns you in Midgaard's Narthex (just south of the CR room north of Temple [3001]).\n")
				b.WriteString(fmt.Sprintf("  - To return to town from The Wilderness: `#wildgoto outpost` -> [%s] (%dE, %dN) -> `enter outpost` -> [%s] -> `book cargo` -> `recall`.\n",
					WildernessGummtonOutsideVnum, gOx, gOy, WildernessGummtonInsideVnum))
				if a.wild.IsWildernessVnum(st.RoomVnum) {
					dist := int(a.wild.Distance(st.RoomVnum, WildernessGummtonOutsideVnum))
					b.WriteString(fmt.Sprintf("  - You are currently %d tiles from Gummton Outpost [%s].", dist, WildernessGummtonOutsideVnum))
				}
				api.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}

			allowWater := false
			var clean []string
			for _, f := range fields {
				if strings.EqualFold(f, "--water") {
					allowWater = true
				} else {
					clean = append(clean, f)
				}
			}
			if len(clean) == 0 {
				return fmt.Errorf("usage: #wildgoto <E> <N> | <E>,<N> | outpost | cr | stop [--water]")
			}

			var targetVnum, targetLabel string
			if strings.EqualFold(clean[0], "outpost") || strings.EqualFold(clean[0], "gummton") {
				targetVnum = WildernessGummtonOutsideVnum
				gOx, gOy, _ := a.wild.OrienteeringPoint(targetVnum)
				targetLabel = fmt.Sprintf("Gummton Outpost (%dE, %dN)", gOx, gOy)
			} else {
				var eStr, nStr string
				if strings.Contains(clean[0], ",") {
					parts := strings.SplitN(clean[0], ",", 2)
					eStr, nStr = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
				} else if len(clean) >= 2 {
					eStr, nStr = clean[0], clean[1]
				} else {
					return fmt.Errorf("usage: #wildgoto <E> <N> | <E>,<N> | outpost | cr | stop [--water]")
				}
				east, err1 := strconv.Atoi(strings.TrimRight(strings.ToUpper(eStr), "E"))
				north, err2 := strconv.Atoi(strings.TrimRight(strings.ToUpper(nStr), "N"))
				if err1 != nil || err2 != nil {
					return fmt.Errorf("invalid coordinates %q %q (expected integers E N, e.g. `#wildgoto 14 130`)", eStr, nStr)
				}
				targetVnum = a.wild.VnumFromOrienteering(east, north)
				if targetVnum == "" {
					return fmt.Errorf("coordinates (%dE, %dN) are out of Wilderness bounds (E: 1..%d, N: 0..%d)",
						east, north, WildernessWidth, WildernessHeight-1)
				}
				targetLabel = fmt.Sprintf("(%dE, %dN)", east, north)
			}

			st := a.Snapshot()
			if !a.wild.IsWildernessVnum(st.RoomVnum) {
				return fmt.Errorf("you must be inside The Wilderness to use #wildgoto (currently [%s] %s)", st.RoomVnum, st.RoomName)
			}
			if st.RoomVnum == targetVnum {
				api.OutputClient(fmt.Sprintf("# [wildgoto] Already at %s [%s]!", targetLabel, targetVnum))
				return nil
			}

			avoid := map[string]struct{}{
				"Mountains": {},
				"Peak":      {},
				"Ocean":     {},
			}
			if !allowWater {
				avoid["Water"] = struct{}{}
			}
			t0 := time.Now()
			path, found := w.FindPath(st.RoomVnum, targetVnum, atlas.PathOptions{
				CharLevel:     st.Level,
				AvoidTerrains: avoid,
				MaxNodes:      80000,
			})
			dur := time.Since(t0)
			if !found {
				return fmt.Errorf("no passable path from [%s] to %s [%s] (try `--water` if flying)", st.RoomVnum, targetLabel, targetVnum)
			}

			cmds := path.Commands()
			api.FlushQueue("move")
			for _, cmd := range cmds {
				api.EnqueueTask(automation.Task{
					Cmd:            cmd,
					Queue:          "move",
					Duration:       180 * time.Millisecond,
					MaxServerQueue: 2,
					Tag:            "wildgoto",
				})
			}
			api.OutputClient(fmt.Sprintf("# [wildgoto] Routing to %s [%s]: %d steps (%d nodes in %s) — `#wildgoto stop` to cancel.\n  %s",
				targetLabel, targetVnum, len(cmds), path.NodesVisited, dur.Round(time.Microsecond), path.Simplified()))
			return nil
		},
	})

	// #map — switch minimap rendering style or pixel-tile zoom
	api.RegisterCommand(&automation.Command{
		Name:        "map",
		Description: "Set map style or zoom: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>",
		Source:      "kallisti",
		Handler: func(args string) error {
			fields := strings.Fields(strings.ToLower(strings.TrimSpace(args)))
			if len(fields) == 0 {
				return fmt.Errorf("usage: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>")
			}
			if fields[0] == "zoom" && len(fields) >= 2 {
				px, err := strconv.Atoi(fields[1])
				if err != nil || px < 12 || px > 64 {
					return fmt.Errorf("zoom must be tile pixels between 12 and 64 (e.g. 16, 24, 32)")
				}
				api.SetTileZoom(px)
				api.OutputClient(fmt.Sprintf("# Map pixel-tile zoom set to %dpx.", px))
				return nil
			}
			st := atlas.MapStyle(fields[0])
			switch st {
			case atlas.MapStyleAuto, atlas.MapStyleTiles, atlas.MapStyle5x3, atlas.MapStyle3x3, atlas.MapStyle1x1, atlas.MapStyleWilderness:
				api.SetMapStyle(st)
				api.OutputClient(fmt.Sprintf("# Map style set to %q (press F8 for full-screen big map).", st))
				return nil
			default:
				return fmt.Errorf("usage: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>")
			}
		},
	})

	// #odometer — view or reset mission metrics
	api.RegisterCommand(&automation.Command{
		Name:        "odometer",
		Description: "View or start mission odometer: #odometer [reset | start <name>]",
		Source:      "kallisti",
		Handler: func(args string) error {
			st := a.Snapshot()
			trimmed := strings.TrimSpace(args)
			if strings.EqualFold(trimmed, "reset") {
				a.odometer.Reset(st.AreaName, st.XP, st.Gold+st.BankGold)
				api.OutputClient("# Odometer reset.")
				return nil
			}
			if strings.HasPrefix(trimmed, "start ") {
				name := strings.TrimSpace(strings.TrimPrefix(trimmed, "start "))
				a.odometer.Start(name, st.XP, st.Gold+st.BankGold)
				api.OutputClient(fmt.Sprintf("# Started odometer mission %q.", name))
				return nil
			}
			recent := a.odometer.Recent(8)
			if len(recent) == 0 {
				api.OutputClient("# No odometer missions recorded yet.")
				return nil
			}
			var b strings.Builder
			b.WriteString("Odometers:\n")
			for _, m := range recent {
				fmt.Fprintf(&b, "  %-16s %8s | %5.1f k/h | %6s xp/h | %6s $/h\n",
					trimLen(m.Mission, 16), m.Elapsed().Round(time.Second), m.KillsPerHour(),
					HumanFormat(m.XPPerHour()), HumanFormat(m.GoldPerHour()))
			}
			api.OutputClient(strings.TrimRight(b.String(), "\n"))
			return nil
		},
	})

	// #scanroom — inspect last RoomWatcher parse
	api.RegisterCommand(&automation.Command{
		Name:        "scanroom",
		Description: "Display last parsed room contents from RoomWatcher",
		Source:      "kallisti",
		Handler: func(_ string) error {
			a.mu.RLock()
			sr := a.watcher.LastRoom()
			a.mu.RUnlock()
			var b strings.Builder
			fmt.Fprintf(&b, "Scanned Room [%s] %s (%s)\n", sr.Vnum, sr.Name, sr.AreaName)
			fmt.Fprintf(&b, "  Mobs: %d | Players: %d | Items: %d | Corpses: %d\n",
				len(sr.Mobs), len(sr.Players), len(sr.Items), len(sr.Corpses))
			for _, m := range sr.Mobs {
				fmt.Fprintf(&b, "  [mob x%d] %s\n", m.Quantity, m.Description)
			}
			for _, p := range sr.Players {
				fmt.Fprintf(&b, "  [pc] %s\n", p.Name)
			}
			for _, c := range sr.Corpses {
				fmt.Fprintf(&b, "  [corpse x%d] %s\n", c.Quantity, c.Description)
			}
			api.OutputClient(strings.TrimRight(b.String(), "\n"))
			return nil
		},
	})

	// #comms / #commstog — filter channels and speakers routed to the F4 Comms panel
	handleCommsCmd := func(args string) error {
		fields := strings.Fields(strings.TrimSpace(args))
		if len(fields) == 0 || strings.EqualFold(fields[0], "status") {
			api.OutputClient("# " + a.comms.Status())
			return nil
		}
		sub := strings.ToLower(fields[0])
		switch {
		case (sub == "channel" || sub == "ch") && len(fields) >= 3:
			on := strings.EqualFold(fields[2], "on")
			a.comms.SetChannel(fields[1], on)
			api.OutputClient(fmt.Sprintf("# [comms] Channel %q -> %s", strings.ToLower(fields[1]), map[bool]string{true: "ON", false: "OFF"}[on]))
		case (sub == "speaker" || sub == "sp") && len(fields) >= 3:
			on := strings.EqualFold(fields[2], "on")
			a.comms.SetSpeaker(fields[1], on)
			api.OutputClient(fmt.Sprintf("# [comms] Speaker %q -> %s", strings.ToLower(fields[1]), map[bool]string{true: "ON (ungagged)", false: "OFF (gagged)"}[on]))
		case sub == "gag" && len(fields) >= 2:
			a.comms.SetSpeaker(fields[1], false)
			api.OutputClient(fmt.Sprintf("# [comms] Gagged speaker %q in Comms panel.", strings.ToLower(fields[1])))
		case sub == "ungag" && len(fields) >= 2:
			a.comms.SetSpeaker(fields[1], true)
			api.OutputClient(fmt.Sprintf("# [comms] Ungagged speaker %q in Comms panel.", strings.ToLower(fields[1])))
		case len(fields) >= 2 && (strings.EqualFold(fields[1], "on") || strings.EqualFold(fields[1], "off")):
			on := strings.EqualFold(fields[1], "on")
			a.comms.SetChannel(sub, on)
			api.OutputClient(fmt.Sprintf("# [comms] Channel %q -> %s", sub, map[bool]string{true: "ON", false: "OFF"}[on]))
		default:
			api.OutputClient("# " + a.comms.Status())
		}
		return nil
	}
	api.RegisterCommand(&automation.Command{
		Name:        "comms",
		Description: "Configure F4 Comms panel filters: #comms [status | <channel> on|off | gag|ungag <speaker>]",
		Source:      "kallisti",
		Handler:     handleCommsCmd,
	})
	api.RegisterCommand(&automation.Command{
		Name:        "commstog",
		Description: "Legacy alias for #comms: #commstog channel|speaker <name> on|off",
		Source:      "kallisti",
		Handler:     handleCommsCmd,
	})
}

// --- Protocol handlers (both GMCP and MSDP supported cleanly) ---

// requestMetaRefresh asks the server for a fresh GMCP Char.Meta snapshot (debounced).
func (a *Adapter) requestMetaRefresh(force bool) {
	a.mu.Lock()
	api := a.api
	atMenu := a.atMenu
	lvl := a.state.Level
	name := a.state.Name
	minGap := 10 * time.Second
	if force {
		minGap = 1500 * time.Millisecond
	}
	if api == nil || atMenu || name == "" || (lvl > 0 && lvl < 20) || (!a.lastMetaReqAt.IsZero() && time.Since(a.lastMetaReqAt) < minGap) {
		a.mu.Unlock()
		return
	}
	a.lastMetaReqAt = time.Now()
	a.mu.Unlock()
	_ = api.SendGMCP("Char.Meta.Get", nil)
}

func (a *Adapter) OnGMCP(pkg string, _ json.RawMessage, decoded any) {
	a.mu.Lock()
	reqMeta := false
	reqMetaForce := false
	defer func() {
		a.mu.Unlock()
		if reqMeta {
			a.requestMetaRefresh(reqMetaForce)
		}
	}()

	m, isMap := decoded.(map[string]any)
	switch pkg {
	case "Char.Name":
		if isMap {
			if s, ok := strField(m, "name"); ok {
				if a.state.Name != "" && !strings.EqualFold(a.state.Name, s) {
					a.state.Group = nil
					a.state.GroupLevel = 0
					a.state.Affects = make(map[string]string)
					a.state.Meta = MetaInfo{}
					a.lastMetaReqAt = time.Time{}
					a.state.Opponent = ""
					a.state.OpponentLevel = 0
					a.state.OpponentNum = 0
					a.state.SkillPts = 0
					a.state.ProfPts = 0
					a.state.HasSkillPts = false
					a.state.HasProfPts = false
					a.state.CarryItems = 0
					a.state.CarryMaxItems = 0
					a.state.CarryWeight = 0
					a.state.CarryMaxWeight = 0
					a.state.HasCarry = false
					reqMeta = true
					reqMetaForce = true
				}
				a.state.Name = s
			}
		}
	case "Char.Base":
		if isMap {
			if s, ok := strField(m, "class"); ok {
				a.state.Class = s
			}
			if s, ok := strField(m, "race"); ok {
				a.state.Race = s
			}
			if n, ok := intField(m, "level"); ok {
				if a.state.Level != n {
					reqMeta = true
					reqMetaForce = true
				}
				a.state.Level = n
			}
			if n, ok := intField(m, "remort_laps_total"); ok {
				a.state.Remorts = n
			}
			if a.state.Level >= 20 && !a.state.Meta.HasData {
				reqMeta = true
			}
		}
	case "Char.Vitals":
		if isMap {
			if n, ok := intField(m, "hp"); ok {
				a.state.HP = n
			}
			if n, ok := intField(m, "maxhp"); ok {
				a.state.HPMax = n
			}
			if n, ok := intField(m, "mana"); ok {
				a.state.MP = n
			}
			if n, ok := intField(m, "maxmana"); ok {
				a.state.MPMax = n
			}
			if n, ok := intField(m, "stamina"); ok {
				a.state.SP = n
			}
			if n, ok := intField(m, "maxstamina"); ok {
				a.state.SPMax = n
			}
		}
	case "Char.Stats":
		if isMap {
			if n, ok := intField(m, "str"); ok {
				a.state.Str = n
			}
			if n, ok := intField(m, "int"); ok {
				a.state.Int = n
			}
			if n, ok := intField(m, "wis"); ok {
				a.state.Wis = n
			}
			if n, ok := intField(m, "dex"); ok {
				a.state.Dex = n
			}
			if n, ok := intField(m, "con"); ok {
				a.state.Con = n
			}
			if n, ok := intField(m, "luk"); ok {
				a.state.Luk = n
			}
			if n, ok := intField(m, "ac"); ok {
				a.state.AC = n
			}
			if n, ok := intField(m, "damroll"); ok {
				a.state.Damroll = n
			}
			if n, ok := intField(m, "hitroll"); ok {
				a.state.Hitroll = n
			}
		}
	case "Char.Status":
		if isMap {
			if s, ok := strField(m, "position"); ok {
				a.state.Position = s
			}
			if s, ok := strField(m, "stance"); ok {
				a.state.Stance = s
			}
			if n, ok := intField(m, "queue"); ok {
				a.state.MudQueue = n
			}
			if n, ok := intField(m, "alignment"); ok {
				a.state.Alignment = n
			}
			if n, ok := intField(m, "wimpy"); ok {
				a.state.Wimpy = n
			}
			if n, ok := intField(m, "hunger"); ok {
				a.state.Hunger = n
			}
			if n, ok := intField(m, "thirst"); ok {
				a.state.Thirst = n
			}
			if s, ok := strField(m, "shapechange_form"); ok {
				a.state.ShapechangeForm = s
			}
			if s, ok := strField(m, "breathweapon"); ok {
				a.state.Breathweapon = s
			}
		}
	case "Char.Worth":
		if isMap {
			if n, ok := int64Field(m, "gold"); ok {
				a.state.Gold = n
			}
			if n, ok := int64Field(m, "bank_gold"); ok {
				a.state.BankGold = n
			}
			if n, ok := int64Field(m, "qpoints"); ok {
				a.state.QPoints = n
			}
			if n, ok := int64Field(m, "bank_qpoints"); ok {
				a.state.QBank = n
			}
			// k5 gmcp_char.cpp emits GET_PRACTICES(ch) (proficiency points) as "practice".
			if n, ok := intField(m, "practice"); ok {
				a.state.ProfPts = n
				a.state.HasProfPts = true
			}
			if n, ok := intField(m, "proficiency"); ok {
				a.state.ProfPts = n
				a.state.HasProfPts = true
			}
			if n, ok := intField(m, "skill_points"); ok {
				a.state.SkillPts = n
				a.state.HasSkillPts = true
			}
			a.odometer.Update(a.state.XP, a.state.Gold+a.state.BankGold)
		}
	case "Char.Carry":
		if isMap {
			if n, ok := intField(m, "items"); ok {
				a.state.CarryItems = n
				a.state.HasCarry = true
			}
			if n, ok := intField(m, "max_items"); ok {
				a.state.CarryMaxItems = n
				a.state.HasCarry = true
			}
			if n, ok := intField(m, "weight"); ok {
				a.state.CarryWeight = n
				a.state.HasCarry = true
			}
			if n, ok := intField(m, "max_weight"); ok {
				a.state.CarryMaxWeight = n
				a.state.HasCarry = true
			}
		}
	case "Char.Experience":
		if isMap {
			prevXP := a.state.XP
			prevHero := a.state.HeroPts
			if n, ok := int64Field(m, "experience"); ok {
				a.state.XP = fixUnsigned32(n)
			}
			if n, ok := int64Field(m, "experience_tnl"); ok {
				a.state.XPTNL = n
			}
			if n, ok := int64Field(m, "hero_points"); ok {
				a.state.HeroPts = n
			}
			if n, ok := int64Field(m, "hero_points_tnl"); ok {
				a.state.HeroTNL = n
			}
			// Refresh Meta Shop costs automatically whenever XP is spent (meta/level) or Hero Points increase!
			if (prevHero > 0 && a.state.HeroPts > prevHero) || (prevXP > 0 && a.state.XP < prevXP) {
				reqMeta = true
				reqMetaForce = true
			}
			a.odometer.Update(a.state.XP, a.state.Gold+a.state.BankGold)
		}
	case "Char.Meta":
		if isMap {
			mi := MetaInfo{
				HasData: true,
				Stats:   make(map[string]MetaStatQuote),
			}
			if n, ok := intField(m, "min_level"); ok {
				mi.MinLevel = n
			}
			if b, ok := m["pools_blocked"].(bool); ok {
				mi.PoolsBlocked = b
			}
			if n, ok := intField(m, "max_stat_sessions"); ok {
				mi.MaxStatSessions = n
			}
			parsePool := func(raw any) MetaPoolQuote {
				pm, ok := raw.(map[string]any)
				if !ok {
					return MetaPoolQuote{}
				}
				var q MetaPoolQuote
				q.XP, _ = int64Field(pm, "xp")
				q.Gold, _ = int64Field(pm, "gold")
				q.GainMin, _ = intField(pm, "gain_min")
				q.GainMax, _ = intField(pm, "gain_max")
				return q
			}
			if pools, ok := m["pools"].(map[string]any); ok {
				mi.HP = parsePool(pools["hp"])
				mi.MP = parsePool(pools["mana"])
				mi.SP = parsePool(pools["stamina"])
			}
			if stats, ok := m["stats"].(map[string]any); ok {
				for _, k := range []string{"str", "int", "wis", "dex", "con", "luk"} {
					if sm, ok := stats[k].(map[string]any); ok {
						var sq MetaStatQuote
						sq.XP, _ = int64Field(sm, "xp")
						sq.Gold, _ = int64Field(sm, "gold")
						sq.Current, _ = intField(sm, "current")
						sq.Max, _ = intField(sm, "max")
						sq.QPoints, _ = intField(sm, "qpoints")
						mi.Stats[k] = sq
					}
				}
			}
			a.state.Meta = mi
		}
	case "Char.Combat":
		if isMap {
			if fighting, ok := m["fighting"].(bool); ok && !fighting {
				a.state.Opponent = ""
				a.state.OpponentLevel = 0
				a.state.OpponentNum = 0
				a.state.OpponentHP = 0
				a.state.OpponentHPMax = 0
				a.state.OpponentSP = 0
				a.state.OpponentSPMax = 0
			} else {
				if s, ok := strField(m, "opponent"); ok {
					a.state.Opponent = s
				}
				if n, ok := intField(m, "level"); ok {
					a.state.OpponentLevel = n
				} else if n, ok := intField(m, "opponent_level"); ok {
					a.state.OpponentLevel = n
				}
				if n, ok := intField(m, "number"); ok {
					a.state.OpponentNum = n
				}
				if n, ok := intField(m, "health"); ok {
					a.state.OpponentHP = n
					a.state.OpponentHPMax = 100
				}
				if n, ok := intField(m, "stamina"); ok {
					a.state.OpponentSP = n
					a.state.OpponentSPMax = 100
				}
			}
		}
	case "Char.Affects":
		if isMap {
			if rawAffs, ok := m["affects"].([]any); ok {
				affs := make(map[string]string, len(rawAffs))
				for _, item := range rawAffs {
					if am, ok := item.(map[string]any); ok {
						name, _ := strField(am, "name")
						dur, _ := strField(am, "duration")
						if dur == "" {
							dur, _ = strField(am, "hours")
						}
						if name != "" {
							affs[name] = dur
						}
					}
				}
				a.state.Affects = affs
			}
		}
	case "Char.Group":
		if isMap {
			if grouped, ok := m["grouped"].(bool); ok && !grouped {
				a.state.Group = nil
				a.state.GroupLevel = 0
			} else {
				if n, ok := intField(m, "level"); ok {
					a.state.GroupLevel = n
				}
				if rawMems, ok := m["members"].([]any); ok {
					a.state.Group = parseGroupMembers(rawMems)
				}
			}
		}
	case "Char.Mount":
		if isMap {
			switch mv := m["mounted"].(type) {
			case bool:
				if !mv {
					a.state.MountName = ""
					a.state.MountHP = 0
					a.state.MountHPMax = 0
					a.state.MountSP = 0
					a.state.MountSPMax = 0
				} else {
					if s, ok := strField(m, "name"); ok {
						a.state.MountName = s
					}
					if n, ok := intField(m, "health"); ok {
						a.state.MountHP = n
					}
					if n, ok := intField(m, "maxhealth"); ok {
						a.state.MountHPMax = n
					}
					if n, ok := intField(m, "stamina"); ok {
						a.state.MountSP = n
					}
					if n, ok := intField(m, "maxstamina"); ok {
						a.state.MountSPMax = n
					}
				}
			case string:
				a.state.MountName = mv
			case map[string]any:
				if s, ok := strField(mv, "name"); ok {
					a.state.MountName = s
				}
			}
		}
	case "Room.Info":
		if isMap {
			a.hasGMCP = true
			a.msdpDraft = msdpRoomDraft{}
			rawVnum := a.state.RoomVnum
			if s, ok := strField(m, "vnum"); ok {
				rawVnum = s
			} else if s, ok := strField(m, "num"); ok {
				rawVnum = s
			}
			roomName := ""
			if s, ok := strField(m, "name"); ok {
				roomName = s
			}
			// K5 emits an empty Room.Info (num="", name="") while at the account menu.
			// Do not flip atMenu=false / enteredOnce=true on that empty menu packet,
			// otherwise auto-relogin aborts before answering `Select an option:`.
			if rawVnum == "" && roomName == "" {
				a.state.RoomVnum = ""
				a.state.RoomName = ""
				a.state.AreaName = ""
				a.state.RoomExits = make(map[string]string)
				return
			}
			a.atMenu = false
			a.enteredOnce = true
			prevVnum := a.state.RoomVnum
			prevArea := a.state.AreaName
			if s, ok := strField(m, "name"); ok {
				a.state.RoomName = s
			}
			if s, ok := strField(m, "area"); ok {
				a.state.AreaName = s
			}
			if s, ok := strField(m, "terrain"); ok {
				a.state.RoomTerrain = s
			}
			if exMap, ok := m["exits"].(map[string]any); ok {
				exits := make(map[string]string, len(exMap))
				for d, v := range exMap {
					exits[d] = fmt.Sprint(v)
				}
				a.state.RoomExits = exits
			}

			if rawVnum == "" || rawVnum == "?" {
				var w *atlas.World
				if a.api != nil {
					w = a.api.World()
				}
				if vnum, varea, ok := a.vmap.OnUnknownRoom(w, a.state.RoomName, a.state.AreaName, a.state.RoomTerrain, a.state.RoomExits); ok {
					a.state.RoomVnum = vnum
					if varea != "" {
						a.state.AreaName = varea
					}
					a.applyPendingFlagsToRoomLocked(w, vnum)
				} else {
					a.state.RoomVnum = rawVnum
				}
			} else {
				a.state.RoomVnum = rawVnum
				a.vmap.OnRealRoom(rawVnum)
				a.wmap.OnRoomChange(rawVnum)
				a.upsertRoomFromStateLocked()
				a.maybeLearnPortalExitLocked(prevVnum, rawVnum)
				a.maybeLearnCardinalExitLocked(prevVnum, rawVnum)
			}
			if a.state.AreaName != "" && !strings.EqualFold(a.state.AreaName, "Unknown") &&
				a.state.AreaName != prevArea && a.state.AreaName != a.odometer.ActiveMission() {
				a.odometer.Start(a.state.AreaName, a.state.XP, a.state.Gold+a.state.BankGold)
			}
			a.advanceTravelLocked(a.state.RoomVnum)
		}
	}
}

func (a *Adapter) OnGMCPItems(location string, items []map[string]any) {
	if !strings.EqualFold(location, "worn") {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.WornItems = items
	var wield, hold, shield, quick string
	for _, it := range items {
		slot, _ := strField(it, "slot")
		name, _ := strField(it, "name")
		switch strings.ToLower(strings.TrimSpace(slot)) {
		case "wield":
			wield = name
		case "hold", "held":
			hold = name
		case "shield":
			shield = name
		case "quickdraw":
			quick = name
		}
	}
	a.state.Wield = wield
	a.state.Hold = hold
	a.state.Shield = shield
	a.state.Quick = quick
}

func (a *Adapter) OnMSDP(variable string, value any) {
	a.mu.Lock()
	defer a.mu.Unlock()

	s := fmt.Sprint(value)
	atoi := func() int { n, _ := strconv.Atoi(s); return n }
	atoi64 := func() int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

	switch strings.ToUpper(variable) {
	case "CHARACTER_NAME":
		a.state.Name = s
	case "RACE":
		a.state.Race = s
	case "CLASS":
		a.state.Class = s
	case "LEVEL":
		a.state.Level = atoi()
	case "REMORT_LAPS_TOTAL":
		a.state.Remorts = atoi()
	case "REMORT_LAPS_IN_CLASS":
		a.state.LapsInClass = atoi()
	case "ALIGNMENT":
		a.state.Alignment = atoi()
	case "POSITION":
		a.state.Position = s
	case "COMBAT_STANCE":
		a.state.Stance = s
	case "STR":
		a.state.Str = atoi()
	case "INT":
		a.state.Int = atoi()
	case "WIS":
		a.state.Wis = atoi()
	case "DEX":
		a.state.Dex = atoi()
	case "CON":
		a.state.Con = atoi()
	case "LUK":
		a.state.Luk = atoi()
	case "AC":
		a.state.AC = atoi()
	case "DAMROLL":
		a.state.Damroll = atoi()
	case "HITROLL":
		a.state.Hitroll = atoi()
	case "WIMPY":
		a.state.Wimpy = atoi()
	case "HUNGER":
		a.state.Hunger = atoi()
	case "THIRST":
		a.state.Thirst = atoi()
	case "HEALTH":
		a.state.HP = atoi()
	case "HEALTH_MAX":
		a.state.HPMax = atoi()
	case "MANA":
		a.state.MP = atoi()
	case "MANA_MAX":
		a.state.MPMax = atoi()
	case "STAMINA":
		a.state.SP = atoi()
	case "STAMINA_MAX":
		a.state.SPMax = atoi()
	case "EXPERIENCE":
		a.state.XP = fixUnsigned32(atoi64())
		a.odometer.Update(a.state.XP, a.state.Gold+a.state.BankGold)
	case "EXPERIENCE_TNL":
		a.state.XPTNL = atoi64()
	case "HERO_POINTS":
		a.state.HeroPts = atoi64()
	case "HERO_POINTS_TNL":
		a.state.HeroTNL = atoi64()
	case "GOLD":
		a.state.Gold = atoi64()
		a.odometer.Update(a.state.XP, a.state.Gold+a.state.BankGold)
	case "BANK_GOLD":
		a.state.BankGold = atoi64()
		a.odometer.Update(a.state.XP, a.state.Gold+a.state.BankGold)
	case "QPOINTS":
		a.state.QPoints = atoi64()
	case "BANK_QPOINTS":
		a.state.QBank = atoi64()
	case "PRACTICE":
		// k5 comm.c emits GET_SKILLPOINTS(ch) as MSDP PRACTICE.
		a.state.SkillPts = atoi()
		a.state.HasSkillPts = true
	case "PROFICIENCY":
		a.state.ProfPts = atoi()
		a.state.HasProfPts = true
	case "WIELD":
		a.state.Wield = s
	case "HOLD":
		a.state.Hold = s
	case "SHIELD":
		a.state.Shield = s
	case "QUICKDRAW":
		a.state.Quick = s
	case "MOUNT_NAME":
		a.state.MountName = s
	case "MOUNT_HEALTH":
		a.state.MountHP = atoi()
	case "MOUNT_HEALTH_MAX":
		a.state.MountHPMax = atoi()
	case "MOUNT_STAMINA":
		a.state.MountSP = atoi()
	case "MOUNT_STAMINA_MAX":
		a.state.MountSPMax = atoi()
	case "OPPONENT_NAME":
		a.state.Opponent = s
	case "OPPONENT_LEVEL":
		a.state.OpponentLevel = atoi()
	case "OPPONENT_NUMBER":
		a.state.OpponentNum = atoi()
	case "OPPONENT_HEALTH":
		a.state.OpponentHP = atoi()
	case "OPPONENT_HEALTH_MAX":
		a.state.OpponentHPMax = atoi()
	case "OPPONENT_STAMINA":
		a.state.OpponentSP = atoi()
	case "OPPONENT_STAMINA_MAX":
		a.state.OpponentSPMax = atoi()
	case "QUEUE":
		a.state.MudQueue = atoi()
	case "ROOM_VNUM":
		if s == "" || s == "0" {
			return
		}
		a.atMenu = false
		a.enteredOnce = true
		if a.hasGMCP {
			return
		}
		a.state.RoomVnum = s
		if a.msdpDraft.hasArea {
			if a.msdpDraft.area != "" && a.msdpDraft.area != a.state.AreaName {
				a.odometer.Start(a.msdpDraft.area, a.state.XP, a.state.Gold+a.state.BankGold)
			}
			a.state.AreaName = a.msdpDraft.area
		}
		if a.msdpDraft.hasName {
			a.state.RoomName = a.msdpDraft.name
		}
		if a.msdpDraft.hasTerrain {
			a.state.RoomTerrain = a.msdpDraft.terrain
		}
		if a.msdpDraft.hasExits {
			a.state.RoomExits = a.msdpDraft.exits
		}
		a.msdpDraft = msdpRoomDraft{}
		a.upsertRoomFromStateLocked()
	case "ROOM_NAME":
		if a.hasGMCP {
			return
		}
		a.msdpDraft.hasName = true
		a.msdpDraft.name = s
	case "ROOM_TERRAIN":
		if a.hasGMCP {
			return
		}
		a.msdpDraft.hasTerrain = true
		a.msdpDraft.terrain = s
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
		// MSDP sends ROOM_EXITS alphabetically BEFORE ROOM_VNUM, so buffer in msdpDraft
		// and only commit atomically when ROOM_VNUM arrives.
		if tbl, ok := value.(map[string]any); ok {
			ex := make(map[string]string, len(tbl))
			for k, v := range tbl {
				ex[k] = fmt.Sprint(v)
			}
			a.msdpDraft.hasExits = true
			a.msdpDraft.exits = ex
		}
	case "AFFECTS":
		if tbl, ok := value.(map[string]any); ok {
			affs := make(map[string]string, len(tbl))
			for k, v := range tbl {
				affs[k] = fmt.Sprint(v)
			}
			a.state.Affects = affs
		}
	case "GROUPLEVEL":
		a.state.GroupLevel = atoi()
	case "GROUP":
		if arr, ok := value.([]any); ok {
			a.state.Group = parseGroupMembers(arr)
		}
	}
}

func (a *Adapter) OnLine(raw, stripped string) {
	a.mu.Lock()
	var w *atlas.World
	if a.api != nil {
		w = a.api.World()
	}
	if vnum, varea, changed := a.vmap.OnLine(w, stripped); changed && vnum != "" {
		a.state.RoomVnum = vnum
		if varea != "" {
			if !strings.EqualFold(varea, "Unknown") && varea != a.state.AreaName && varea != a.odometer.ActiveMission() {
				a.odometer.Start(varea, a.state.XP, a.state.Gold+a.state.BankGold)
			}
			a.state.AreaName = varea
		}
		a.applyPendingFlagsToRoomLocked(w, vnum)
	}
	if a.wild.IsWildernessVnum(a.state.RoomVnum) {
		a.wmap.OnLine(w, a.state.RoomVnum, stripped)
	}
	area := a.state.AreaName
	charName := strings.TrimSpace(a.state.Name)
	api := a.api
	a.watcher.OnLine(raw, stripped, area)
	a.parseSkillProfPointsLocked(stripped)
	prunedMsg := a.maybePruneStalePortalLocked(stripped, time.Now())
	sellEv := a.detectSellEventLocked(stripped, time.Now())
	a.mu.Unlock()

	if api != nil && prunedMsg != "" {
		api.OutputClient(prunedMsg)
	}
	if api != nil && sellEv != nil {
		api.DispatchEvent("kallisti.sell", sellEv)
	}

	if api != nil && a.comms != nil {
		if cRaw, cStripped, msg, ok := a.comms.Route(raw, stripped, time.Now()); ok {
			isSelf := msg.Speaker == "you" || (charName != "" && strings.EqualFold(msg.Speaker, charName))
			silent := isSelf || msg.Channel == "market_info"
			api.AppendComms(cRaw, cStripped, silent)
		}
	}
}

var (
	reScoreSkillPts = regexp.MustCompile(`(?:Skill Points|SkillPts):\s+(\d+)`)
	reScoreProfPts  = regexp.MustCompile(`(?:Proficiency Pts|ProfPts):\s+(\d+)`)
	rePracSummary   = regexp.MustCompile(`You have (\d+) proficiency points? and (\d+) skill points?\.`)
	reLevelSkillPts = regexp.MustCompile(`now have (\d+) skill points?`)
)

func (a *Adapter) parseSkillProfPointsLocked(stripped string) {
	if stripped == "" {
		return
	}
	if m := rePracSummary.FindStringSubmatch(stripped); len(m) == 3 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			a.state.ProfPts = n
			a.state.HasProfPts = true
		}
		if n, err := strconv.Atoi(m[2]); err == nil {
			a.state.SkillPts = n
			a.state.HasSkillPts = true
		}
		return
	}
	if m := reScoreSkillPts.FindStringSubmatch(stripped); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			a.state.SkillPts = n
			a.state.HasSkillPts = true
		}
	}
	if m := reScoreProfPts.FindStringSubmatch(stripped); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			a.state.ProfPts = n
			a.state.HasProfPts = true
		}
	}
	if m := reLevelSkillPts.FindStringSubmatch(stripped); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			a.state.SkillPts = n
			a.state.HasSkillPts = true
		}
	}
}

func (a *Adapter) applyPendingFlagsToRoomLocked(w *atlas.World, vnum string) {
	if w == nil || vnum == "" || vnum == "?" || a.state.RoomName == "" {
		return
	}
	key := strings.ToLower(strings.TrimSpace(a.state.RoomName))
	flags, ok := a.pendingFlags[key]
	if !ok {
		return
	}
	if r, exists := w.GetRoom(vnum); exists {
		applyRoomFlags(&r, flags)
		w.UpsertRoom(r)
	}
	delete(a.pendingFlags, key)
}

func (a *Adapter) OnPrompt(_, _ string) {
	a.mu.Lock()
	st := a.state
	sr, ok := a.watcher.OnPrompt(st.RoomVnum, "", st.AreaName, st.RoomTerrain)
	if !ok {
		a.mu.Unlock()
		return
	}
	api := a.api
	parsedName := strings.TrimSpace(sr.Name)
	stateName := strings.TrimSpace(st.RoomName)

	// Only merge ANSI header flags onto the current room if the captured room header matches
	// the atomic GMCP/MSDP RoomName (prompt text can arrive before Room.Info when walking).
	// If it doesn't match yet, stash the flags by room name so upsertRoomFromStateLocked applies them
	// the moment Room.Info / ROOM_VNUM arrives.
	if parsedName != "" && !strings.EqualFold(parsedName, stateName) {
		if len(sr.Flags) > 0 {
			if len(a.pendingFlags) > 16 {
				a.pendingFlags = make(map[string]map[string]bool)
			}
			a.pendingFlags[strings.ToLower(parsedName)] = sr.Flags
		}
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	if api == nil || st.RoomVnum == "" || st.RoomVnum == "?" {
		return
	}
	if !sr.HasHeader && len(sr.Flags) == 0 {
		return
	}
	w := api.World()
	if w == nil {
		return
	}
	existing, exists := w.GetRoom(st.RoomVnum)
	if !exists {
		return
	}
	if sr.HasHeader {
		if syncRoomHeaderFlags(&existing, sr.Flags) {
			w.UpsertRoom(existing)
		}
	} else if len(sr.Flags) > 0 {
		applyRoomFlags(&existing, sr.Flags)
		w.UpsertRoom(existing)
	}
}

func syncRoomHeaderFlags(r *atlas.Room, flags map[string]bool) bool {
	changed := false
	set := func(dst *bool, val bool) {
		if *dst != val {
			*dst = val
			changed = true
		}
	}
	set(&r.Bank, flags["Bank"])
	set(&r.SetRecall, flags["SetRecall"])
	set(&r.WildMagic, flags["Wild Magic"])
	set(&r.RegenHP, flags["RegenHp"])
	set(&r.RegenMP, flags["RegenMp"])
	set(&r.RegenSP, flags["RegenSp"])
	set(&r.NoMagic, flags["NoMagic"])
	set(&r.NoRecall, flags["Warded"])
	return changed
}

func applyRoomFlags(r *atlas.Room, flags map[string]bool) {
	if len(flags) == 0 {
		return
	}
	r.Bank = r.Bank || flags["Bank"]
	r.SetRecall = r.SetRecall || flags["SetRecall"]
	r.WildMagic = r.WildMagic || flags["Wild Magic"]
	r.RegenHP = r.RegenHP || flags["RegenHp"]
	r.RegenMP = r.RegenMP || flags["RegenMp"]
	r.RegenSP = r.RegenSP || flags["RegenSp"]
	r.NoMagic = r.NoMagic || flags["NoMagic"]
	r.NoRecall = r.NoRecall || flags["Warded"]
}

func isHiddenExit(ex atlas.Exit) bool {
	if ex.Metadata == nil {
		return false
	}
	v, ok := ex.Metadata["hidden"]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

func normalizeCardinalCommand(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) != 1 {
		return ""
	}
	switch strings.ToLower(fields[0]) {
	case "n", "north":
		return "north"
	case "s", "south":
		return "south"
	case "e", "east":
		return "east"
	case "w", "west":
		return "west"
	case "u", "up":
		return "up"
	case "d", "down":
		return "down"
	default:
		return ""
	}
}

func (a *Adapter) upsertRoomFromStateLocked() {
	if a.api == nil || a.state.RoomVnum == "" || a.state.RoomVnum == "?" {
		return
	}
	w := a.api.World()
	if w == nil {
		return
	}
	existing, exists := w.GetRoom(a.state.RoomVnum)
	if !exists {
		existing = atlas.Room{
			MUD:   "kallisti",
			Vnum:  a.state.RoomVnum,
			Exits: make(map[string]atlas.Exit),
		}
	}
	if a.state.AreaName != "" {
		existing.AreaName = a.state.AreaName
	}
	if a.state.RoomName != "" {
		existing.Name = a.state.RoomName
		key := strings.ToLower(strings.TrimSpace(a.state.RoomName))
		if flags, ok := a.pendingFlags[key]; ok {
			applyRoomFlags(&existing, flags)
			delete(a.pendingFlags, key)
		}
	}
	if a.state.RoomTerrain != "" {
		existing.Terrain = a.state.RoomTerrain
	}
	existing.LastVisited = time.Now()
	type doorBackfill struct {
		nbrVnum string
		revDir  string
		door    string
	}
	var backfills []doorBackfill
	if len(a.state.RoomExits) > 0 {
		// Replace standard cardinal exits with fresh server exits so stale directions never linger,
		// while preserving custom/portal exits and learned hidden exits (e.g. EX_HIDDEN trapdoors).
		for _, d := range []string{"north", "south", "east", "west", "up", "down"} {
			if _, ok := a.state.RoomExits[d]; !ok {
				if cur, exists := existing.Exits[d]; exists && cur.Commands == "" && !isHiddenExit(cur) {
					delete(existing.Exits, d)
				}
			}
		}
		for dir, toVal := range a.state.RoomExits {
			ex := existing.Exits[dir]
			ex.FromVnum = a.state.RoomVnum
			ex.Direction = dir
			if isHiddenExit(ex) {
				delete(ex.Metadata, "hidden")
			}
			if toVal == "L" {
				ex.Locks = true
				ex.Closes = true
			} else if toVal == "C" {
				ex.Closes = true
			} else if toVal != "" && toVal != "?" {
				ex.ToVnum = toVal
				// If the destination room already exists with an unlinked reverse door exit (e.g. closed "C"/"L"),
				// back-fill its ToVnum (and mirror any learned Door keyword) so the map and pathfinder stay connected!
				if rev, okRev := reverseDir[dir]; okRev {
					if nbr, hasNbr := w.GetRoom(toVal); hasNbr {
						if nbrEx, hasRev := nbr.Exits[rev]; hasRev {
							if ex.Door == "" && nbrEx.Door != "" {
								ex.Door = nbrEx.Door
							}
							if nbrEx.ToVnum == "" || (nbrEx.Door == "" && ex.Door != "") {
								bfDoor := ""
								if nbrEx.Door == "" && ex.Door != "" {
									bfDoor = ex.Door
								}
								backfills = append(backfills, doorBackfill{nbrVnum: toVal, revDir: rev, door: bfDoor})
							}
						}
					}
				}
			}
			existing.Exits[dir] = ex
		}
	}
	w.UpsertRoom(existing)
	for _, bf := range backfills {
		w.SetExit(bf.nbrVnum, bf.revDir, a.state.RoomVnum, bf.door, "")
	}
}

var (
	portalVerbNeedsArg = map[string]bool{
		"enter": true, "climb": true, "board": true, "crawl": true,
		"cross": true, "jump": true, "leap": true, "step": true,
		"pass": true, "pull": true, "push": true, "turn": true,
		"press": true, "touch": true, "move": true, "scale": true,
		"swim": true, "dive": true,
	}
	portalStandaloneVerb = map[string]bool{
		"in": true, "out": true, "leave": true, "dive": true,
	}
	standardCardinalDirs = map[string]bool{
		"north": true, "south": true, "east": true, "west": true, "up": true, "down": true,
		"n": true, "s": true, "e": true, "w": true, "u": true, "d": true,
	}
	rePortalMissing = regexp.MustCompile(`(?i)^(?:You do(?: not|n't) see (?:that|an? .+) here\.|You can't find this item!|(?:Enter|Climb|Board|Crawl|Cross|Jump|Leap|Touch|Pull|Push|Turn|Press) what\?|There is no .+ here\.|You can't (?:enter|climb|board) that\.)`)
)

func normalizePortalCommand(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	verb := strings.ToLower(fields[0])
	if standardCardinalDirs[verb] {
		return ""
	}
	if len(fields) == 1 {
		if portalStandaloneVerb[verb] {
			return verb
		}
		return ""
	}
	if portalVerbNeedsArg[verb] {
		return strings.ToLower(strings.Join(fields, " "))
	}
	return ""
}

// OnCommandSent observes outgoing MUD commands so non-cardinal portal/traversal commands
// (e.g. `enter portal`, `enter tree`, `climb ladder`, `board ship`) can be automatically
// recorded as custom Atlas exits whenever they move the player to a different room.
func (a *Adapter) OnCommandSent(cmd string) {
	norm := normalizePortalCommand(cmd)
	cardDir := normalizeCardinalCommand(cmd)
	a.mu.Lock()
	defer a.mu.Unlock()
	if cardDir != "" {
		a.lastPortalCmd = ""
		a.lastPortalFrom = ""
		a.lastPortalAt = time.Time{}
		if a.state.RoomVnum != "" && a.state.RoomVnum != "?" {
			a.lastCardinalDir = cardDir
			a.lastCardinalFrom = a.state.RoomVnum
			a.lastCardinalAt = time.Now()
		}
		return
	}
	if norm == "" {
		// A non-portal command (e.g. `recall`, `home`) clears any stale pending portal/cardinal move.
		if strings.TrimSpace(cmd) != "" {
			a.lastPortalCmd = ""
			a.lastPortalFrom = ""
			a.lastPortalAt = time.Time{}
			a.lastCardinalDir = ""
			a.lastCardinalFrom = ""
			a.lastCardinalAt = time.Time{}
		}
		return
	}
	a.lastCardinalDir = ""
	a.lastCardinalFrom = ""
	a.lastCardinalAt = time.Time{}
	if a.state.RoomVnum == "" || a.state.RoomVnum == "?" {
		return
	}
	a.lastPortalCmd = norm
	a.lastPortalFrom = a.state.RoomVnum
	a.lastPortalAt = time.Now()
}

// maybeLearnCardinalExitLocked resolves hidden cardinal exits (EX_HIDDEN, omitted from GMCP Room.Info)
// and unlinked closed/locked door exits whenever walking a cardinal direction moves between two numeric rooms.
func (a *Adapter) maybeLearnCardinalExitLocked(prevVnum, newVnum string) {
	if a.api == nil || a.lastCardinalDir == "" {
		return
	}
	if prevVnum == "" || prevVnum == "?" || newVnum == "" || newVnum == "?" || prevVnum == newVnum {
		return
	}
	if a.lastCardinalFrom != prevVnum || time.Since(a.lastCardinalAt) > 5*time.Second {
		a.lastCardinalDir = ""
		a.lastCardinalFrom = ""
		return
	}
	dir := a.lastCardinalDir
	a.lastCardinalDir = ""
	a.lastCardinalFrom = ""
	a.lastCardinalAt = time.Time{}

	w := a.api.World()
	if w == nil {
		return
	}
	prevRoom, ok := w.GetRoom(prevVnum)
	if !ok {
		return
	}
	ex, exists := prevRoom.Exits[dir]
	if exists && ex.ToVnum == newVnum {
		return
	}
	if !exists {
		ex = atlas.Exit{
			FromVnum:  prevVnum,
			Direction: dir,
			ToVnum:    newVnum,
			MaxLevel:  110,
			Metadata:  map[string]any{"hidden": true},
		}
		if prevRoom.Exits == nil {
			prevRoom.Exits = make(map[string]atlas.Exit)
		}
		prevRoom.Exits[dir] = ex
		w.UpsertRoom(prevRoom)
		a.api.OutputClient(fmt.Sprintf("# [atlas] Learned hidden exit: [%s] -%s-> [%s]", prevVnum, dir, newVnum))
		return
	}
	if ex.ToVnum == "" {
		w.SetExit(prevVnum, dir, newVnum, "", "")
	}
}

func (a *Adapter) maybeLearnPortalExitLocked(prevVnum, newVnum string) {
	if a.api == nil || a.lastPortalCmd == "" {
		return
	}
	if prevVnum == "" || prevVnum == "?" || newVnum == "" || newVnum == "?" || prevVnum == newVnum {
		return
	}
	if a.lastPortalFrom != prevVnum || time.Since(a.lastPortalAt) > 5*time.Second {
		a.lastPortalCmd = ""
		a.lastPortalFrom = ""
		return
	}
	cmd := a.lastPortalCmd
	a.lastPortalCmd = ""
	a.lastPortalFrom = ""
	a.lastPortalAt = time.Time{}

	w := a.api.World()
	if w == nil {
		return
	}
	prevRoom, ok := w.GetRoom(prevVnum)
	if !ok {
		return
	}
	// Do not add a duplicate portal exit if a standard cardinal exit already leads to newVnum.
	for dir, ex := range prevRoom.Exits {
		if standardCardinalDirs[strings.ToLower(dir)] && ex.ToVnum == newVnum {
			return
		}
	}
	if existing, exists := prevRoom.Exits[cmd]; exists && existing.ToVnum == newVnum && existing.Commands == cmd {
		return
	}
	if w.SetExit(prevVnum, cmd, newVnum, "", cmd) {
		a.api.OutputClient(fmt.Sprintf("# [atlas] Learned portal exit: [%s] -> [%s] via '%s'", prevVnum, newVnum, cmd))
	}
}

func (a *Adapter) maybePruneStalePortalLocked(stripped string, now time.Time) string {
	if a.api == nil || a.lastPortalCmd == "" || a.lastPortalFrom == "" {
		return ""
	}
	if now.Sub(a.lastPortalAt) > 2500*time.Millisecond {
		return ""
	}
	if !rePortalMissing.MatchString(strings.TrimSpace(stripped)) {
		return ""
	}
	cmd := a.lastPortalCmd
	from := a.lastPortalFrom
	a.lastPortalCmd = ""
	a.lastPortalFrom = ""
	a.lastPortalAt = time.Time{}

	if standardCardinalDirs[strings.ToLower(cmd)] {
		return ""
	}
	w := a.api.World()
	if w == nil {
		return ""
	}
	r, ok := w.GetRoom(from)
	if !ok {
		return ""
	}
	if _, exists := r.Exits[cmd]; !exists {
		return ""
	}
	if w.DeleteExit(from, cmd) {
		return fmt.Sprintf("# [atlas] Removed stale portal exit '%s' from [%s] (no longer present).", cmd, from)
	}
	return ""
}

func (a *Adapter) Snapshot() State {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cp := a.state
	cp.Affects = make(map[string]string, len(a.state.Affects))
	for k, v := range a.state.Affects {
		cp.Affects[k] = v
	}
	cp.Group = append([]GroupMember(nil), a.state.Group...)
	if len(a.state.Meta.Stats) > 0 {
		cp.Meta.Stats = make(map[string]MetaStatQuote, len(a.state.Meta.Stats))
		for k, v := range a.state.Meta.Stats {
			cp.Meta.Stats[k] = v
		}
	}
	return cp
}

func (a *Adapter) Vitals() mud.GenericVitals {
	st := a.Snapshot()
	oppPct := 0
	if st.Opponent != "" {
		if st.OpponentHPMax > 0 {
			oppPct = (st.OpponentHP * 100) / st.OpponentHPMax
		} else {
			oppPct = st.OpponentHP
		}
	}
	return mud.GenericVitals{
		Name:        st.Name,
		Class:       st.Class,
		Level:       st.Level,
		HP:          st.HP,
		HPMax:       st.HPMax,
		MP:          st.MP,
		MPMax:       st.MPMax,
		SP:          st.SP,
		SPMax:       st.SPMax,
		XP:          st.XP,
		XPTNL:       st.XPTNL,
		Gold:        st.Gold,
		RoomName:    st.RoomName,
		RoomVnum:    st.RoomVnum,
		AreaName:    st.AreaName,
		InCombat:    st.Opponent != "" || st.OpponentNum > 0,
		Opponent:    st.Opponent,
		OpponentPct: oppPct,
		Wilderness:  st.AreaName == "The Wilderness" || a.wild.IsWildernessVnum(st.RoomVnum),
	}
}

// --- Custom Kallisti Sidebar Panels ---

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7dcfff"))
	keyStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7"))
	valStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#e0e6ff"))
	mutedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#565f89"))
	warnStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#f7768e"))
)

// RenderLeftPanel renders Kallisti Character, Stats, Worth, Affects, and Group.
// RenderLeftPanel renders Kallisti Character, Stats, TrueColor Vitals, Rebased Hero Bar, Affects, and Rich Group.
func (a *Adapter) RenderLeftPanel(width int) string {
	st := a.Snapshot()
	var b strings.Builder

	b.WriteString(titleStyle.Render("Character") + "\n")
	if st.Name != "" {
		fmt.Fprintf(&b, "%s\n", valStyle.Render(trimLen(fmt.Sprintf("%s %s %s [%d]", st.Name, st.Race, st.Class, st.Level), width)))
		fmt.Fprintf(&b, "%s%d %s%d %s%d %s%d %s%d %s%d\n",
			keyStyle.Render("S:"), st.Str, keyStyle.Render("I:"), st.Int, keyStyle.Render("W:"), st.Wis,
			keyStyle.Render("D:"), st.Dex, keyStyle.Render("C:"), st.Con, keyStyle.Render("L:"), st.Luk)
		fmt.Fprintf(&b, "%s %s  %s %s\n",
			keyStyle.Render("XP:"), HumanFormat(float64(st.XP)),
			keyStyle.Render("TNL:"), HumanFormat(float64(st.XPTNL)))
		fmt.Fprintf(&b, "%s %s  %s %s\n",
			keyStyle.Render("Gold:"), HumanFormat(float64(st.Gold)),
			keyStyle.Render("Bank:"), HumanFormat(float64(st.BankGold)))
		fmt.Fprintf(&b, "%s %s  %s %s\n",
			keyStyle.Render("QP:"), HumanFormat(float64(st.QPoints)),
			keyStyle.Render("QBk:"), HumanFormat(float64(st.QBank)))
		skpStr := "-"
		if st.HasSkillPts {
			skpStr = strconv.Itoa(st.SkillPts)
		}
		prfStr := "-"
		if st.HasProfPts {
			prfStr = strconv.Itoa(st.ProfPts)
		}
		fmt.Fprintf(&b, "%s %s  %s %s\n",
			keyStyle.Render("SkP:"), skpStr,
			keyStyle.Render("Prf:"), prfStr)
		if st.HasCarry {
			invText := fmt.Sprintf("%d/%d", st.CarryItems, st.CarryMaxItems)
			if st.CarryMaxItems > 0 && st.CarryItems*100 >= st.CarryMaxItems*85 {
				invText = warnStyle.Render(invText)
			}
			wtText := fmt.Sprintf("%d/%d", st.CarryWeight, st.CarryMaxWeight)
			if st.CarryMaxWeight > 0 && st.CarryWeight*100 >= st.CarryMaxWeight*85 {
				wtText = warnStyle.Render(wtText)
			}
			fmt.Fprintf(&b, "%s %s  %s %s\n",
				keyStyle.Render("Inv:"), invText,
				keyStyle.Render("Wt:"), wtText)
		}
	} else {
		b.WriteString(mutedStyle.Render("(awaiting GMCP/MSDP)") + "\n")
	}

	b.WriteString("\n" + titleStyle.Render("Vitals") + "\n")
	b.WriteString(hpGradientGauge("HP", st.HP, st.HPMax, width-2) + "\n")
	b.WriteString(gradientGauge("MP", st.MP, st.MPMax, width-2, [3]int{99, 102, 241}, [3]int{56, 189, 248}) + "\n")
	b.WriteString(gradientGauge("SP", st.SP, st.SPMax, width-2, [3]int{217, 119, 6}, [3]int{252, 211, 77}) + "\n")
	if st.MountName != "" && (st.MountHPMax > 0 || st.MountSPMax > 0) {
		b.WriteString(mountDualGauge(st.MountHP, st.MountHPMax, st.MountSP, st.MountSPMax, width-2) + "\n")
	}
	if showHero, earned, span := rebasedHeroProgress(st.Level, st.HeroPts, st.HeroTNL); showHero {
		b.WriteString(gradientGauge("HR", int(earned), int(span), width-2, [3]int{168, 85, 247}, [3]int{236, 72, 153}) + "\n")
	}

	if len(st.Affects) > 0 {
		b.WriteString("\n" + titleStyle.Render("Affects") + "\n")
		keys := make([]string, 0, len(st.Affects))
		for k := range st.Affects {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i >= 8 {
				fmt.Fprintf(&b, "%s\n", mutedStyle.Render(fmt.Sprintf("... +%d more", len(keys)-8)))
				break
			}
			fmt.Fprintf(&b, "%-16s %s\n", trimLen(k, 16), valStyle.Render(st.Affects[k]))
		}
	}

	if metaSec := renderMetaSection(st, width); metaSec != "" {
		b.WriteString("\n" + metaSec)
	}

	if len(st.Group) > 0 {
		b.WriteString("\n" + titleStyle.Render(fmt.Sprintf("Group (L%d)", st.GroupLevel)) + "\n")
		for i, gm := range st.Group {
			if i >= 6 {
				fmt.Fprintf(&b, "%s\n", mutedStyle.Render(fmt.Sprintf("... +%d more", len(st.Group)-6)))
				break
			}
			b.WriteString(renderGroupMemberRow(gm, width-2) + "\n")
		}
	}

	return b.String()
}

// classMetaHPSWeights returns exact k5 per-class Hero Point multipliers for HP, MP, SP (enums.cpp).
func classMetaHPSWeights(className string) (hp, mp, sp float64) {
	switch strings.ToLower(strings.TrimSpace(className)) {
	case "dreadlord", "ranger":
		return 2.30, 1.30, 1.50
	case "paladin", "valkyrie":
		return 2.30, 1.50, 1.30
	case "barbarian":
		return 2.45, 0.10, 1.65
	case "druid":
		return 1.90, 2.35, 0.95
	case "templar":
		return 2.00, 2.20, 1.00
	case "prophet":
		return 1.70, 2.80, 0.85
	case "wizard", "necromancer":
		return 1.75, 2.80, 0.80
	case "monk":
		return 2.25, 1.50, 1.50
	case "samurai":
		return 2.40, 0.20, 1.95
	case "assassin":
		return 2.40, 0.10, 1.70
	case "bard":
		return 2.10, 1.70, 1.50
	case "demoniac":
		return 2.25, 1.60, 1.55
	default:
		return 2.00, 1.50, 1.50
	}
}

// classMetaPoolScaling returns exact k5 regen_rates.cpp base-pool scaling factors:
// hpDiv for hit_base_bonus (5/6/7), mpTier for mana_base_bonus (1..4), spMult for stamina_base_bonus (1.0/1.1/1.2).
func classMetaPoolScaling(className string) (hpDiv float64, mpTier int, spMult float64) {
	switch strings.ToLower(strings.TrimSpace(className)) {
	case "dreadlord", "paladin", "ranger", "samurai":
		return 5.0, 2, 1.1
	case "fighter":
		return 5.0, 1, 1.1
	case "barbarian":
		return 5.0, 1, 1.2
	case "valkyrie", "champion":
		return 6.0, 2, 1.1
	case "monk", "monastic", "bard":
		return 6.0, 2, 1.2
	case "assassin", "thief":
		return 6.0, 1, 1.2
	case "templar", "priest":
		return 6.0, 3, 1.0
	case "demoniac":
		return 6.0, 4, 1.0
	case "druid":
		return 7.0, 3, 1.0
	case "prophet", "wizard", "necromancer", "necruid", "mage":
		return 7.0, 4, 1.0
	case "pacifist":
		return 7.0, 1, 1.2
	default:
		return 6.0, 2, 1.1
	}
}

// statMetaHeroValue computes the exact Hero Points gained from +1 natural stat at current level
// (flat +10 plus permanent HP/MP/SP pool deltas from k5 regen_rates.cpp).
func statMetaHeroValue(statKey string, st State, wHP, wMP, wSP float64) float64 {
	h := 10.0
	sq, ok := st.Meta.Stats[statKey]
	if !ok {
		return h
	}
	lvl := st.Level
	if lvl <= 0 {
		lvl = 99
	}
	hpDiv, mpTier, spMult := classMetaPoolScaling(st.Class)

	conHP := func(con int) int {
		cm := float64(con)/2.0 + math.Sqrt(float64(con)*4.0)
		b := int(cm * float64(lvl) / hpDiv)
		if b < lvl {
			b = lvl
		}
		return b + con*2
	}
	manaBonus := func(intel, wis int) int {
		wm := float64(wis)/5.5 + math.Sqrt(float64(wis)*1.5)
		im := 0.5 + math.Sqrt(float64(intel)/2.8)
		switch mpTier {
		case 1:
			return int((im/4.0 + wm/4.0) * float64(lvl) / 5.0)
		case 2:
			return int((im/3.0 + wm*0.66) * float64(lvl) / 3.5)
		case 3:
			return int((im/2.0 + wm) * float64(lvl) / 2.0)
		default:
			return int((im + wm) * float64(lvl) / 2.0)
		}
	}
	stamBonus := func(dex, con int) int {
		return int(float64(lvl+dex+con) * spMult)
	}

	curInt := st.Meta.Stats["int"].Current
	curWis := st.Meta.Stats["wis"].Current
	curDex := st.Meta.Stats["dex"].Current
	curCon := st.Meta.Stats["con"].Current

	switch statKey {
	case "con":
		dhp := conHP(sq.Current+1) - conHP(sq.Current)
		dsp := stamBonus(curDex, sq.Current+1) - stamBonus(curDex, sq.Current)
		h += float64(dhp)*wHP + float64(dsp)*wSP
	case "wis":
		dmp := manaBonus(curInt, sq.Current+1) - manaBonus(curInt, sq.Current)
		h += float64(dmp) * wMP
	case "int":
		dmp := manaBonus(sq.Current+1, curWis) - manaBonus(sq.Current, curWis)
		h += float64(dmp) * wMP
	case "dex":
		dsp := stamBonus(sq.Current+1, curCon) - stamBonus(sq.Current, curCon)
		h += float64(dsp) * wSP
	case "str", "luk":
		// Flat +10 Hero Points (no base HP/MP/SP pool formula in k5 regen_rates.cpp).
	}
	return h
}

func renderMetaSection(st State, width int) string {
	mi := st.Meta
	if !mi.HasData {
		return ""
	}
	minLvl := mi.MinLevel
	if minLvl <= 0 {
		minLvl = 20
	}
	if st.Level > 0 && st.Level < minLvl {
		return ""
	}

	type metaRow struct {
		label     string
		xp        int64
		xpPerHero float64
		eligible  bool
		qpoints   int
	}

	wHP, wMP, wSP := classMetaHPSWeights(st.Class)
	poolRow := func(label string, q MetaPoolQuote, w float64) metaRow {
		avgGain := float64(q.GainMin+q.GainMax) / 2.0
		if avgGain <= 0 {
			avgGain = 4.0
		}
		avgHero := avgGain * w
		ratio := 0.0
		if q.XP > 0 && avgHero > 0 {
			ratio = float64(q.XP) / avgHero
		}
		return metaRow{
			label:     label,
			xp:        q.XP,
			xpPerHero: ratio,
			eligible:  !mi.PoolsBlocked && q.XP > 0 && ratio > 0,
		}
	}

	rows := []metaRow{
		poolRow("HP", mi.HP, wHP),
		poolRow("MP", mi.MP, wMP),
		poolRow("SP", mi.SP, wSP),
	}

	// Include best-efficiency uncapped natural stat (Current < Max) if any remain (e.g. leveling alts).
	var bestStat *metaRow
	for _, k := range []string{"con", "wis", "dex", "int", "str", "luk"} {
		sq, ok := mi.Stats[k]
		if !ok || sq.XP <= 0 || sq.Max <= 0 || sq.Current >= sq.Max {
			continue
		}
		heroVal := statMetaHeroValue(k, st, wHP, wMP, wSP)
		cand := metaRow{
			label:     strings.ToUpper(k),
			xp:        sq.XP,
			xpPerHero: float64(sq.XP) / heroVal,
			eligible:  sq.QPoints == 0,
			qpoints:   sq.QPoints,
		}
		if bestStat == nil || cand.xpPerHero < bestStat.xpPerHero || (cand.xpPerHero == bestStat.xpPerHero && cand.xp < bestStat.xp) {
			c := cand
			bestStat = &c
		}
	}
	if bestStat != nil {
		rows = append(rows, *bestStat)
	}

	bestIdx := -1
	for i, r := range rows {
		if !r.eligible || r.xp <= 0 || r.xpPerHero <= 0 {
			continue
		}
		if bestIdx == -1 || r.xpPerHero < rows[bestIdx].xpPerHero-1 ||
			(absFloat(r.xpPerHero-rows[bestIdx].xpPerHero) <= 1 && r.xp < rows[bestIdx].xp) {
			bestIdx = i
		}
	}

	var b strings.Builder
	hdr := titleStyle.Render("Meta")
	if mi.PoolsBlocked {
		hdr += " " + warnStyle.Render("(blocked)")
	} else if mi.MaxStatSessions > 0 {
		hdr += " " + keyStyle.Render(fmt.Sprintf("(MS:%d)", mi.MaxStatSessions))
	}
	b.WriteString(hdr + "\n")

	starStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#facc15"))
	bestRowStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7dcfff"))
	bestReadyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#4ade80"))
	readyCheckStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#4ade80"))

	for i, r := range rows {
		if r.xp <= 0 {
			continue
		}
		isBest := (i == bestIdx)
		affordable := st.XP >= r.xp && r.eligible
		costStr := HumanFormat(float64(r.xp))
		effStr := HumanFormat(r.xpPerHero) + "/h"

		statusStr := ""
		if affordable {
			statusStr = readyCheckStyle.Render("✓")
		} else if isBest && r.xp > 0 {
			pct := int((float64(st.XP) / float64(r.xp)) * 100)
			if pct < 0 {
				pct = 0
			} else if pct > 99 {
				pct = 99
			}
			statusStr = mutedStyle.Render(fmt.Sprintf("%d%%", pct))
		} else if r.qpoints > 0 {
			statusStr = mutedStyle.Render(fmt.Sprintf("%dqp", r.qpoints))
		}

		prefix := "  "
		if isBest {
			prefix = starStyle.Render("★") + " "
		}

		core := fmt.Sprintf("%-3s %-6s %s", r.label, costStr, effStr)
		if width > 0 && len(core) > width-5 {
			core = fmt.Sprintf("%-3s %s", r.label, costStr)
		}
		if isBest {
			if affordable {
				core = bestReadyStyle.Render(core)
			} else {
				core = bestRowStyle.Render(core)
			}
		} else {
			core = keyStyle.Render(fmt.Sprintf("%-3s", r.label)) + " " +
				valStyle.Render(fmt.Sprintf("%-6s", costStr)) + " " +
				mutedStyle.Render(effStr)
		}

		if statusStr != "" {
			fmt.Fprintf(&b, "%s%s %s\n", prefix, core, statusStr)
		} else {
			fmt.Fprintf(&b, "%s%s\n", prefix, core)
		}
	}

	return b.String()
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// RenderRightPanel renders Travel progress, Kallisti Combat, Equipment, and Odometer metrics.
func (a *Adapter) RenderRightPanel(width int) string {
	st := a.Snapshot()
	a.mu.RLock()
	tr := a.travel
	a.mu.RUnlock()

	var b strings.Builder

	if tr.active && tr.totalSteps > 0 {
		b.WriteString(titleStyle.Render("Travel") + "\n")
		fmt.Fprintf(&b, "%s %s\n",
			lipgloss.NewStyle().Foreground(lipgloss.Color("#22d3ee")).Render("»"),
			valStyle.Render(trimLen(tr.destName, max(6, width-3))))
		step := tr.step
		if step > tr.totalSteps {
			step = tr.totalSteps
		}
		b.WriteString(gradientGauge(fmt.Sprintf("%d/%d", step, tr.totalSteps), step, tr.totalSteps, width-2, [3]int{34, 211, 238}, [3]int{52, 211, 153}) + "\n\n")
	}

	b.WriteString(titleStyle.Render("Combat") + "\n")
	posLine := trimLen(st.Position, 10)
	if st.Stance != "" {
		stTag := trimLen(st.Stance, 10)
		if strings.EqualFold(st.Stance, "aggressive") {
			posLine += " " + warnStyle.Render("["+stTag+"]")
		} else {
			posLine += " " + keyStyle.Render("["+stTag+"]")
		}
	}
	fmt.Fprintf(&b, "%s %s%d\n", valStyle.Render(posLine), keyStyle.Render("Aln:"), st.Alignment)
	fmt.Fprintf(&b, "%s%d %s%d %s%d\n",
		keyStyle.Render("AC:"), st.AC, keyStyle.Render("Dam:"), st.Damroll, keyStyle.Render("Hit:"), st.Hitroll)
	if st.Wield != "" {
		fmt.Fprintf(&b, "%s %s\n", keyStyle.Render("Wld:"), trimLen(st.Wield, max(6, width-6)))
	} else {
		fmt.Fprintf(&b, "%s %s\n", keyStyle.Render("Wld:"), warnStyle.Render("(none)"))
	}
	if st.Hold != "" {
		fmt.Fprintf(&b, "%s %s\n", keyStyle.Render("Hld:"), trimLen(st.Hold, max(6, width-6)))
	}
	if st.Quick != "" {
		fmt.Fprintf(&b, "%s %s\n", keyStyle.Render("Qdr:"), trimLen(st.Quick, max(6, width-6)))
	}
	// Always reserve 2 rows for target + OH gauge so panels below Combat never jump vertically between kills.
	if st.Opponent != "" {
		oppLabel := st.Opponent
		if st.OpponentLevel > 0 {
			oppLabel = fmt.Sprintf("[L%d] %s", st.OpponentLevel, st.Opponent)
		}
		b.WriteString(warnStyle.Render("× "+trimLen(oppLabel, max(6, width-3))) + "\n")
		b.WriteString(gradientGauge("OH", st.OpponentHP, max(1, st.OpponentHPMax), width-2, [3]int{225, 29, 72}, [3]int{251, 146, 60}) + "\n")
	} else {
		b.WriteString(mutedStyle.Render("· (no target)") + "\n")
		barW := max(5, (width-2)-len("OH")-6)
		b.WriteString(fmt.Sprintf("%s %s %s\n",
			mutedStyle.Render("OH"),
			truecolorGradientBar(0, barW, [3]int{45, 52, 78}, [3]int{45, 52, 78}),
			mutedStyle.Render("  --")))
	}

	recent := a.odometer.Recent(3)
	if len(recent) > 0 {
		b.WriteString("\n" + titleStyle.Render("Odometers") + "\n")
		for _, m := range recent {
			fmt.Fprintf(&b, "%-9s %5s/h %4.0fk/h\n",
				trimLen(m.Mission, 9), HumanFormat(m.XPPerHour()), m.KillsPerHour())
		}
	}

	return b.String()
}

// Exact Legends of Kallisti heroToLvl[50] table (levels 50->51 through 99->100) for rebasing Hero progress.
var heroToLvl = [50]int64{
	3000, 3800, 4600, 5400, 6200, 6800, 7400, 8000, 8500, 9000,
	9500, 10000, 10500, 11000, 11500, 12000, 12500, 13000, 13500, 14000,
	14400, 14800, 15200, 15600, 16000, 16400, 16800, 17200, 17600, 18000,
	18400, 18800, 19200, 19600, 20000, 20400, 20800, 21200, 21600, 22000,
	22400, 22800, 23200, 23600, 24000, 24300, 24600, 24900, 25200, 25555,
}

// rebasedHeroProgress hides the Hero bar unless level is 50..99 with positive HeroTNL (GH#83)
// and subtracts the previous level's baseline hero points so progress spans 0%..100% cleanly (GH#99).
func rebasedHeroProgress(level int, heroPts, heroTNL int64) (show bool, earned, span int64) {
	if level < 50 || level >= 100 || heroTNL <= 0 {
		return false, 0, 0
	}
	idx := level - 50
	target := heroToLvl[idx]
	var base int64
	if idx > 0 {
		base = heroToLvl[idx-1]
	}
	span = target - base
	if span <= 0 {
		return false, 0, 0
	}
	earned = span - heroTNL
	if earned < 0 {
		earned = 0
	}
	if earned > span {
		earned = span
	}
	return true, earned, span
}

func (a *Adapter) advanceTravelLocked(curVnum string) {
	if !a.travel.active || curVnum == "" {
		return
	}
	a.travel.step++
	api := a.api
	tr := a.travel
	if curVnum == tr.destVnum {
		a.travel.active = false
		if api != nil {
			go api.DispatchEvent("travel.done", map[string]any{
				"dest_vnum": tr.destVnum,
				"dest_name": tr.destName,
				"ok":        true,
				"steps":     tr.step,
				"reason":    "arrived",
			})
		}
		return
	}
	if time.Since(tr.startedAt) > 90*time.Second || tr.step > tr.totalSteps+8 {
		a.travel.active = false
		if api != nil {
			go api.DispatchEvent("travel.done", map[string]any{
				"dest_vnum": tr.destVnum,
				"dest_name": tr.destName,
				"ok":        false,
				"steps":     tr.step,
				"reason":    "timeout",
			})
		}
		return
	}
	if api != nil {
		go api.DispatchEvent("travel.progress", map[string]any{
			"dest_vnum":    tr.destVnum,
			"dest_name":    tr.destName,
			"step":         tr.step,
			"total":        tr.totalSteps,
			"current_vnum": curVnum,
		})
	}
}

func (a *Adapter) finishTravel(ok bool, reason string) {
	a.mu.Lock()
	if !a.travel.active {
		a.mu.Unlock()
		return
	}
	tr := a.travel
	a.travel.active = false
	api := a.api
	a.mu.Unlock()
	if api != nil {
		api.DispatchEvent("travel.done", map[string]any{
			"dest_vnum": tr.destVnum,
			"dest_name": tr.destName,
			"ok":        ok,
			"steps":     tr.step,
			"reason":    reason,
		})
	}
}

var (
	reHaggleIncrease = regexp.MustCompile(`^You haggle to increase the price by (\d+) coins?\.`)
	reSellTellCoins  = regexp.MustCompile(`tells you, '.*?(\d+)\s*(?:gold\s*)?coins?`)
	reKeeperNowHas   = regexp.MustCompile(`^(.+?) now has (.+?)\.$`)
	reSellHoldings   = regexp.MustCompile(`^You sell your holdings of (.+?) for (\d+) coins\.$`)
	reSellShares     = regexp.MustCompile(`^You sell (\d+) shares of (.+?) for (\d+) gold`)
)

func (a *Adapter) detectSellEventLocked(stripped string, now time.Time) map[string]any {
	if m := reHaggleIncrease.FindStringSubmatch(stripped); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			a.sells.pendingHaggle = n
			a.sells.haggleAt = now
		}
		return nil
	}
	if m := reSellTellCoins.FindStringSubmatch(stripped); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			a.sells.pendingGold = n
			a.sells.goldAt = now
		}
		return nil
	}
	if m := reKeeperNowHas.FindStringSubmatch(stripped); m != nil {
		if strings.HasPrefix(m[1], "You ") || now.Sub(a.sells.goldAt) > 3*time.Second {
			return nil
		}
		gold := a.sells.pendingGold
		var haggle int64
		if now.Sub(a.sells.haggleAt) <= 3*time.Second {
			haggle = a.sells.pendingHaggle
		}
		a.sells.pendingGold = 0
		a.sells.pendingHaggle = 0
		a.sells.totalSells++
		a.sells.totalGold += gold
		a.sells.totalHaggle += haggle
		return map[string]any{
			"keeper": m[1],
			"item":   m[2],
			"gold":   gold,
			"haggle": haggle,
		}
	}
	if m := reSellHoldings.FindStringSubmatch(stripped); m != nil {
		gold, _ := strconv.ParseInt(m[2], 10, 64)
		a.sells.totalSells++
		a.sells.totalGold += gold
		return map[string]any{"keeper": "market", "item": m[1], "gold": gold, "haggle": int64(0)}
	}
	if m := reSellShares.FindStringSubmatch(stripped); m != nil {
		gold, _ := strconv.ParseInt(m[3], 10, 64)
		a.sells.totalSells++
		a.sells.totalGold += gold
		return map[string]any{"keeper": "MGSE", "item": m[2], "gold": gold, "haggle": int64(0)}
	}
	return nil
}

// truecolorGradientBar renders a smooth 24-bit RGB interpolated fractional block progress bar.
func truecolorGradientBar(pct float64, barW int, cStart, cEnd [3]int) string {
	if barW < 1 {
		barW = 1
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 1 {
		pct = 1
	}
	fracBlocks := [9]rune{' ', '▏', '▎', '▍', '▌', '▋', '▊', '▉', '█'}
	exact := pct * float64(barW)
	full := int(exact)
	rem := int((exact - float64(full)) * 8.0)
	if full >= barW {
		full = barW
		rem = 0
	}

	var b strings.Builder
	b.Grow(barW * 20)
	interp := func(pos int) (int, int, int) {
		t := 0.0
		if barW > 1 {
			t = float64(pos) / float64(barW-1)
		}
		r := cStart[0] + int(float64(cEnd[0]-cStart[0])*t)
		g := cStart[1] + int(float64(cEnd[1]-cStart[1])*t)
		bl := cStart[2] + int(float64(cEnd[2]-cStart[2])*t)
		return r, g, bl
	}
	for i := 0; i < full; i++ {
		r, g, bl := interp(i)
		fmt.Fprintf(&b, "\x1b[38;2;%d;%d;%dm█", r, g, bl)
	}
	empty := barW - full
	if rem > 0 && empty > 0 {
		r, g, bl := interp(full)
		fmt.Fprintf(&b, "\x1b[48;2;28;34;52m\x1b[38;2;%d;%d;%dm%c", r, g, bl, fracBlocks[rem])
		empty--
	}
	if empty > 0 {
		b.WriteString("\x1b[48;2;28;34;52m\x1b[38;2;45;52;78m")
		b.WriteString(strings.Repeat(" ", empty))
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

func gradientGauge(label string, cur, maxVal, width int, cStart, cEnd [3]int) string {
	if maxVal <= 0 {
		return fmt.Sprintf("%s %s", keyStyle.Render(label), mutedStyle.Render("--"))
	}
	pct := float64(cur) / float64(maxVal)
	barW := max(5, width-len(label)-6)
	bar := truecolorGradientBar(pct, barW, cStart, cEnd)
	return fmt.Sprintf("%s %s %3d%%", keyStyle.Render(label), bar, int(pct*100))
}

func hpGradientColors(pct float64) ([3]int, [3]int) {
	switch {
	case pct < 0.35:
		return [3]int{225, 29, 72}, [3]int{251, 113, 133}
	case pct < 0.70:
		return [3]int{245, 158, 11}, [3]int{253, 224, 71}
	default:
		return [3]int{45, 212, 191}, [3]int{74, 222, 128}
	}
}

func hpGradientGauge(label string, cur, maxVal, width int) string {
	pct := 1.0
	if maxVal > 0 {
		pct = float64(cur) / float64(maxVal)
	}
	cStart, cEnd := hpGradientColors(pct)
	return gradientGauge(label, cur, maxVal, width, cStart, cEnd)
}

// mountDualGauge renders mount HP (left, HP severity gradient) and mount SP (right, SP amber gradient)
// on a single compact line aligned flush with HP/MP/SP gauges.
func mountDualGauge(hp, hpMax, sp, spMax, width int) string {
	spStart, spEnd := [3]int{217, 119, 6}, [3]int{252, 211, 77}
	if hpMax > 0 && spMax <= 0 {
		return hpGradientGauge("MT", hp, hpMax, width)
	}
	if spMax > 0 && hpMax <= 0 {
		return gradientGauge("MT", sp, spMax, width, spStart, spEnd)
	}
	if hpMax <= 0 && spMax <= 0 {
		return fmt.Sprintf("%s %s", keyStyle.Render("MT"), mutedStyle.Render("--"))
	}
	hpPct := float64(hp) / float64(hpMax)
	spPct := float64(sp) / float64(spMax)
	hpStart, hpEnd := hpGradientColors(hpPct)

	// Layout: "MT <hpBar> 100% <spBar> 100%" => 14 fixed cells + hpBarW + spBarW == width.
	avail := width - 14
	if avail >= 4 {
		hpBarW := (avail + 1) / 2
		spBarW := avail / 2
		hpBar := truecolorGradientBar(hpPct, hpBarW, hpStart, hpEnd)
		spBar := truecolorGradientBar(spPct, spBarW, spStart, spEnd)
		return fmt.Sprintf("%s %s %3d%% %s %3d%%",
			keyStyle.Render("MT"), hpBar, int(hpPct*100), spBar, int(spPct*100))
	}
	barW := max(2, (width-10)/2)
	hpBar := truecolorGradientBar(hpPct, barW, hpStart, hpEnd)
	spBar := truecolorGradientBar(spPct, barW, spStart, spEnd)
	return fmt.Sprintf("%s %s%3d %s%3d",
		keyStyle.Render("MT"), hpBar, int(hpPct*100), spBar, int(spPct*100))
}

func renderGroupMemberRow(gm GroupMember, width int) string {
	// Use strictly 1-cell-wide symbols so leader/member/combat rows align cleanly in all terminals.
	badge := "\x1b[38;2;74;222;128m●\x1b[0m"
	if !gm.WithLeader {
		badge = "\x1b[1;38;2;251;113;133m!\x1b[0m"
	} else if gm.IsLeader {
		badge = "\x1b[38;2;250;204;21m◆\x1b[0m"
	} else if strings.Contains(strings.ToLower(gm.Flags), "fight") {
		badge = "\x1b[38;2;248;113;113m×\x1b[0m"
	}

	hpPct := float64(gm.Health) / 100.0
	var hpStart, hpEnd [3]int
	switch {
	case gm.Health < 40:
		hpStart, hpEnd = [3]int{225, 29, 72}, [3]int{251, 113, 133}
	case gm.Health < 75:
		hpStart, hpEnd = [3]int{245, 158, 11}, [3]int{253, 224, 71}
	default:
		hpStart, hpEnd = [3]int{45, 212, 191}, [3]int{74, 222, 128}
	}

	spColor := "\x1b[38;2;148;163;184m"
	if gm.Stamina < 50 {
		spColor = "\x1b[38;2;251;146;60m"
	}
	// Layout: "<badge> <name> <bar> <sp>" => 2 + nameW + 1 + barW + 1 + 4 = nameW + barW + 8
	nameW := max(5, min(7, width-14))
	barW := max(5, width-nameW-8)
	miniBar := truecolorGradientBar(hpPct, barW, hpStart, hpEnd)
	return fmt.Sprintf("%s %-*s %s %s%3ds\x1b[0m",
		badge, nameW, trimLen(gm.Name, nameW), miniBar, spColor, gm.Stamina)
}

func parseGroupMembers(arr []any) []GroupMember {
	out := make([]GroupMember, 0, len(arr))
	for _, elem := range arr {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		gm := GroupMember{}
		gm.Name, _ = strField(m, "name")
		gm.Class, _ = strField(m, "class")
		if gm.Class == "" {
			gm.Class, _ = strField(m, "cls")
		}
		gm.Level, _ = intField(m, "level")
		gm.Health, _ = intField(m, "health")
		gm.Mana, _ = intField(m, "mana")
		gm.Stamina, _ = intField(m, "stamina")
		gm.Flags, _ = strField(m, "flags")
		if v, ok := strField(m, "is_leader"); ok && (v == "1" || v == "true") {
			gm.IsLeader = true
		}
		if v, ok := strField(m, "with_leader"); ok && (v == "1" || v == "true") {
			gm.WithLeader = true
		}
		out = append(out, gm)
	}
	return out
}

func fixUnsigned32(v int64) int64 {
	if v < 0 {
		return v & 0xffffffff
	}
	return v
}

func strField(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	return fmt.Sprint(v), true
}

func intField(m map[string]any, key string) (int, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch tv := v.(type) {
	case float64:
		return int(tv), true
	case int:
		return tv, true
	case string:
		n, err := strconv.Atoi(tv)
		return n, err == nil
	}
	return 0, false
}

func int64Field(m map[string]any, key string) (int64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch tv := v.(type) {
	case float64:
		return int64(tv), true
	case int64:
		return tv, true
	case int:
		return int64(tv), true
	case string:
		n, err := strconv.ParseInt(tv, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func trimLen(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}

func parseAffectHours(raw string) int {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0
	}
	if strings.Contains(s, "perm") || s == "-1" {
		return 999
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	if n, err := strconv.Atoi(fields[0]); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(fields[0], 64); err == nil {
		return int(f)
	}
	return 0
}

func resolvePassword(passwordCmd, passwordEnv string) string {
	if strings.TrimSpace(passwordCmd) != "" {
		out, err := exec.Command("sh", "-c", passwordCmd).Output()
		if err == nil {
			if pw := strings.TrimRight(string(out), "\r\n"); pw != "" {
				return pw
			}
		}
	}
	envKey := passwordEnv
	if envKey == "" {
		envKey = "MUD_PASSWORD"
	}
	return os.Getenv(envKey)
}
