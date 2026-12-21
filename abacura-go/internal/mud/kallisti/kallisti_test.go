package kallisti

import (
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
)

type testSessionAPI struct {
	w        *atlas.World
	cfg      config.SessionConfig
	triggers *automation.TriggerManager
	sent     []string
	secrets  []string
}

func (t *testSessionAPI) SessionName() string                                    { return "test" }
func (t *testSessionAPI) SessionConfig() config.SessionConfig                    { return t.cfg }
func (t *testSessionAPI) World() *atlas.World                                    { return t.w }
func (t *testSessionAPI) OutputClient(string)                                    {}
func (t *testSessionAPI) HandleInput(string)                                     {}
func (t *testSessionAPI) SendRawCommand(cmd string)                              { t.sent = append(t.sent, cmd) }
func (t *testSessionAPI) SendSecret(sec string)                                  { t.secrets = append(t.secrets, sec) }
func (t *testSessionAPI) EnqueueTask(automation.Task) uint64                     { return 0 }
func (t *testSessionAPI) FlushQueue(string) int                                  { return 0 }
func (t *testSessionAPI) RegisterCommand(*automation.Command)                    {}
func (t *testSessionAPI) AddTrigger(tr *automation.Trigger) (string, error) {
	if t.triggers != nil {
		return t.triggers.Add(tr)
	}
	return "", nil
}
func (t *testSessionAPI) AppendComms(string, string)                             {}
func (t *testSessionAPI) SetMapStyle(atlas.MapStyle)                             {}
func (t *testSessionAPI) SetTileZoom(int)                                        {}

func TestWildernessGridHoleAndCoordinates(t *testing.T) {
	var g WildernessGrid

	x, y, ok := g.Point("87523")
	if !ok {
		t.Fatalf("expected valid point for 87523")
	}
	// Hole is at (325, 49), so 87523 is shifted right to (326, 49).
	if x != 326 || y != 49 {
		t.Fatalf("Point(87523) = (%d,%d), want (326,49)", x, y)
	}
	if got := g.VnumAt(325, 49); got != "" {
		t.Fatalf("expected hole at (325,49), got %q", got)
	}
	if got := g.VnumAt(324, 49); got != "87522" {
		t.Fatalf("VnumAt(324,49) = %q, want 87522", got)
	}
	if got := g.VnumAt(326, 48); got != "87173" {
		t.Fatalf("VnumAt(326,48) = %q, want 87173", got)
	}

	exits := g.VirtualExits("87523")
	if _, hasWest := exits["west"]; hasWest {
		t.Fatalf("expected west exit into hole to be blocked for 87523")
	}
	if exits["north"].ToVnum != "87173" {
		t.Fatalf("expected north exit 87173, got %+v", exits["north"])
	}
}

func TestKallistiGMCPMSDPAndRoomWatcher(t *testing.T) {
	a := New()

	// Feed GMCP vitals & unknown package (must not fail).
	a.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 1200, "maxhp": 1500, "mana": 800, "maxmana": 1000})
	a.OnGMCP("Char.Worth", nil, map[string]any{"gold": 50000, "bank_gold": 125000, "qpoints": 42, "bank_qpoints": 100})
	a.OnGMCP("Future.UnknownPkg", nil, map[string]any{"foo": "bar"})

	// Feed MSDP room & opponent.
	a.OnMSDP("ROOM_VNUM", "3001")
	a.OnMSDP("ROOM_NAME", "Market Square")
	a.OnMSDP("AREA_NAME", "Midgaard City")
	a.OnMSDP("OPPONENT_NAME", "a feral orc")
	a.OnMSDP("OPPONENT_HEALTH", "65")
	a.OnMSDP("OPPONENT_HEALTH_MAX", "100")

	v := a.Vitals()
	if v.HP != 1200 || v.HPMax != 1500 || !v.InCombat || v.Opponent != "a feral orc" || v.OpponentPct != 65 {
		t.Fatalf("unexpected vitals: %+v", v)
	}

	// Test RoomWatcher parsing ANSI room dump.
	a.OnLine("\x1b[1;35mMarket Square [ Bank SetRecall ] [ N S E W ]\x1b[0m", "Market Square [ Bank SetRecall ] [ N S E W ]")
	a.OnLine("\x1b[1;37mA city guard stands here. [2]\x1b[0m", "A city guard stands here. [2]")
	a.OnLine("\x1b[0;37mA slain goblin corpse is lying here.\x1b[0m", "A slain goblin corpse is lying here.")
	sr, ok := a.watcher.OnPrompt("3001", "Market Square", "Midgaard City", "City")
	if !ok {
		t.Fatalf("expected RoomWatcher to parse captured room")
	}
	if !sr.Flags["Bank"] || !sr.Flags["SetRecall"] {
		t.Fatalf("expected Bank + SetRecall flags, got %v", sr.Flags)
	}
	if len(sr.Mobs) != 1 || sr.Mobs[0].Quantity != 2 {
		t.Fatalf("expected 1 mob entry with qty 2, got %+v", sr.Mobs)
	}
	if len(sr.Corpses) != 1 {
		t.Fatalf("expected 1 corpse, got %+v", sr.Corpses)
	}
}

func TestMSDPNoStaleExitSelfLoop(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// Room 2205 arrives atomically via GMCP Room.Info.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "2205", "name": "Forest Road", "area": "Barrow Mounds", "terrain": "Forest Path",
		"exits": map[string]any{"north": "2202", "south": "2208", "east": "2204"},
	})

	// Walk south to 2208: Kallisti sends MSDP ROOM_EXITS *before* ROOM_VNUM alphabetically!
	a.OnMSDP("ROOM_EXITS", map[string]any{"north": "2205", "south": "2207", "east": "2209"})
	a.OnMSDP("ROOM_VNUM", "2208")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "2208", "name": "Forest Road", "area": "Barrow Mounds", "terrain": "Forest Path",
		"exits": map[string]any{"north": "2205", "south": "2207", "east": "2209"},
	})

	r2205, ok := w.GetRoom("2205")
	if !ok {
		t.Fatalf("room 2205 missing from atlas")
	}
	if got := r2205.Exits["north"].ToVnum; got != "2202" {
		t.Fatalf("room 2205 north exit was corrupted to %q (want 2202)", got)
	}
	r2208, ok := w.GetRoom("2208")
	if !ok || r2208.Exits["north"].ToVnum != "2205" {
		t.Fatalf("room 2208 north exit = %+v, want 2205", r2208.Exits["north"])
	}
}

func TestAutoLoginSendsSecretSilently(t *testing.T) {
	t.Setenv("TEST_KALLISTI_PW", "s3cr3t!")
	tm := automation.NewTriggerManager()
	api := &testSessionAPI{
		w:        atlas.NewWorld("kallisti", nil),
		triggers: tm,
		cfg: config.SessionConfig{
			AccountName:   "satori",
			PasswordEnv:   "TEST_KALLISTI_PW",
			CharacterName: "kensho",
		},
	}
	a := New()
	a.InitSession(api)

	tm.Process(&automation.LineContext{Stripped: "Enter your account name. If you do not have an account..."})
	tm.Process(&automation.LineContext{Stripped: "Please enter your account password:"})
	tm.Process(&automation.LineContext{Stripped: "Which character would you like to play?"})

	if len(api.sent) != 2 || api.sent[0] != "satori" || api.sent[1] != "kensho" {
		t.Fatalf("expected account + character sent normally, got %v", api.sent)
	}
	if len(api.secrets) != 1 || api.secrets[0] != "s3cr3t!" {
		t.Fatalf("expected password sent silently via SendSecret, got %v", api.secrets)
	}
}
