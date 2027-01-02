package kallisti

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
)

type dispatchedEvent struct {
	name string
	data any
}

type testSessionAPI struct {
	mu       sync.Mutex
	w        *atlas.World
	cfg      config.SessionConfig
	triggers *automation.TriggerManager
	cmds     []*automation.Command
	sent     []string
	secrets  []string
	events   []dispatchedEvent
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
func (t *testSessionAPI) RegisterCommand(c *automation.Command)                  { t.cmds = append(t.cmds, c) }
func (t *testSessionAPI) AddTrigger(tr *automation.Trigger) (string, error) {
	if t.triggers != nil {
		return t.triggers.Add(tr)
	}
	return "", nil
}
func (t *testSessionAPI) AddTicker(*automation.Ticker) string                    { return "" }
func (t *testSessionAPI) SendGMCP(pkg string, _ any) error {
	t.mu.Lock()
	t.events = append(t.events, dispatchedEvent{name: "send_gmcp:" + pkg})
	t.mu.Unlock()
	return nil
}
func (t *testSessionAPI) AppendComms(string, string, bool)                       {}
func (t *testSessionAPI) DispatchEvent(ev string, data any) {
	t.mu.Lock()
	t.events = append(t.events, dispatchedEvent{name: ev, data: data})
	t.mu.Unlock()
}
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

	// Feed GMCP vitals, mount, & unknown package (must not fail).
	a.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 1200, "maxhp": 1500, "mana": 800, "maxmana": 1000})
	a.OnGMCP("Char.Mount", nil, map[string]any{"mounted": true, "name": "the fire drake", "health": 19189, "maxhealth": 19189, "stamina": 2043, "maxstamina": 2043})
	if st := a.Snapshot(); st.MountName != "the fire drake" || st.MountHP != 19189 || st.MountSP != 2043 {
		t.Fatalf("unexpected mount snapshot: %+v", st)
	}
	a.OnGMCP("Char.Mount", nil, map[string]any{"mounted": false})
	if st := a.Snapshot(); st.MountName != "" || st.MountHP != 0 {
		t.Fatalf("expected cleared mount after mounted=false, got %+v", st)
	}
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

func TestPromptBeforeRoomInfoDoesNotCorruptPreviousRoom(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// Standing in Temple of Midgaard (3001).
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "3001", "name": "The Temple Of Midgaard", "area": "Midgaard City", "terrain": "Inside",
		"exits": map[string]any{"north": "3054", "south": "3005"},
	})

	// Walk south to 3005 (The Temple Plaza): room text + prompt + partial MSDP arrive BEFORE Room.Info!
	a.OnMSDP("ROOM_EXITS", map[string]any{"north": "3001", "south": "3014", "west": "3004"})
	a.OnMSDP("ROOM_NAME", "The Temple Plaza")
	a.OnLine("\x1b[1;35mThe Temple Plaza [ Bank SetRecall ] [ N S W ]\x1b[0m", "The Temple Plaza [ Bank SetRecall ] [ N S W ]")
	a.OnPrompt("< Pif | 9618h >", "< Pif | 9618h >")

	// 3001 must NOT be renamed to "The Temple Plaza" or get a north -> 3001 self-loop!
	r3001, ok := w.GetRoom("3001")
	if !ok {
		t.Fatalf("room 3001 missing")
	}
	if r3001.Name != "The Temple Of Midgaard" {
		t.Fatalf("room 3001 name corrupted to %q", r3001.Name)
	}
	if got := r3001.Exits["north"].ToVnum; got != "3054" {
		t.Fatalf("room 3001 north exit corrupted to %q (want 3054)", got)
	}
	if r3001.Bank {
		t.Fatalf("room 3001 should not inherit 3005's Bank flag")
	}

	// Now Room.Info for 3005 arrives — stashed flags should apply cleanly to 3005.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "3005", "name": "The Temple Plaza", "area": "Midgaard City", "terrain": "City",
		"exits": map[string]any{"north": "3001", "south": "3014", "west": "3004"},
	})
	r3005, ok := w.GetRoom("3005")
	if !ok {
		t.Fatalf("room 3005 missing")
	}
	if r3005.Name != "The Temple Plaza" || !r3005.Bank || !r3005.SetRecall {
		t.Fatalf("room 3005 expected Bank+SetRecall flags applied from stashed prompt, got %+v", r3005)
	}
	if r3005.Exits["north"].ToVnum != "3001" {
		t.Fatalf("room 3005 north exit = %+v, want 3001", r3005.Exits["north"])
	}
}

func TestMSDPOnlyAtomicRoomCommitOnVnum(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// First room arrives purely via MSDP (alphabetical order).
	a.OnMSDP("AREA_NAME", "Midgaard City")
	a.OnMSDP("ROOM_EXITS", map[string]any{"north": "3054", "south": "3005"})
	a.OnMSDP("ROOM_NAME", "The Temple Of Midgaard")
	a.OnMSDP("ROOM_TERRAIN", "Inside")
	a.OnMSDP("ROOM_VNUM", "3001")

	// Move south: partial MSDP arrives, then prompt, then ROOM_VNUM.
	a.OnMSDP("ROOM_EXITS", map[string]any{"north": "3001", "south": "3014"})
	a.OnMSDP("ROOM_NAME", "The Temple Plaza")
	a.OnLine("\x1b[1;35mThe Temple Plaza [ N S ]\x1b[0m", "The Temple Plaza [ N S ]")
	a.OnPrompt("< Pif >", "< Pif >")

	// Before ROOM_VNUM arrives, 3001 must still be intact.
	r3001, _ := w.GetRoom("3001")
	if r3001.Name != "The Temple Of Midgaard" || r3001.Exits["north"].ToVnum != "3054" {
		t.Fatalf("3001 corrupted before ROOM_VNUM: %+v", r3001)
	}

	// Now ROOM_VNUM arrives and atomically commits 3005.
	a.OnMSDP("ROOM_VNUM", "3005")
	r3005, ok := w.GetRoom("3005")
	if !ok || r3005.Name != "The Temple Plaza" || r3005.Exits["north"].ToVnum != "3001" {
		t.Fatalf("3005 not atomically committed on ROOM_VNUM: %+v", r3005)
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

func TestGMCPCombatClearAndWornWeaponSync(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Combat", nil, map[string]any{
		"fighting": true,
		"opponent": "a battering ram",
		"level":    94,
		"number":   2,
		"health":   75,
	})
	if st := a.Snapshot(); st.Opponent != "a battering ram" || st.OpponentLevel != 94 || st.OpponentNum != 2 {
		t.Fatalf("expected active combat state, got %+v", st)
	}

	// End of combat sends {"fighting":false} with no opponent/number keys.
	a.OnGMCP("Char.Combat", nil, map[string]any{"fighting": false})
	if st := a.Snapshot(); st.Opponent != "" || st.OpponentLevel != 0 || st.OpponentNum != 0 || st.OpponentHP != 0 {
		t.Fatalf("expected combat state cleared on fighting=false, got %+v", st)
	}

	// Merged GMCP worn items should keep wield/hold/quickdraw live even without MSDP.
	a.OnGMCPItems("worn", []map[string]any{
		{"slot": "wield", "name": "a heavy flaming broadsword"},
		{"slot": "hold", "name": "the spine of a stingray"},
		{"slot": "quickdraw", "name": "the Fulgent Harvest"},
	})
	st := a.Snapshot()
	if st.Wield != "a heavy flaming broadsword" || st.Hold != "the spine of a stingray" || st.Quick != "the Fulgent Harvest" {
		t.Fatalf("expected worn slots synced from GMCP items, got wield=%q hold=%q quick=%q", st.Wield, st.Hold, st.Quick)
	}
	panel := a.RenderRightPanel(34)
	if !strings.Contains(panel, "Wld:") || !strings.Contains(panel, "Hld:") || !strings.Contains(panel, "Qdr:") {
		t.Fatalf("expected Wld/Hld/Qdr in Combat sidebar panel, got:\n%s", panel)
	}
}

func TestAccountMenuSwitchCommandAndRosterParsing(t *testing.T) {
	tm := automation.NewTriggerManager()
	api := &testSessionAPI{
		w:        atlas.NewWorld("kallisti", nil),
		triggers: tm,
		cfg: config.SessionConfig{
			AccountName:   "bhang",
			CharacterName: "pif",
		},
	}
	a := New()
	a.InitSession(api)

	// Simulate being in-game as Pif.
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Pif"})
	a.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 9000, "maxhp": 9600})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "60274", "name": "The Overlook", "area": "Mortal Residences"})

	// Invoke #switch krug while in-game.
	var swCmd *automation.Command
	for _, c := range api.cmds {
		if c.Name == "switch" {
			swCmd = c
			break
		}
	}
	if swCmd == nil {
		t.Fatalf("expected #switch command registered")
	}
	if err := swCmd.Handler("krug"); err != nil {
		t.Fatalf("#switch krug error: %v", err)
	}
	if len(api.sent) != 1 || api.sent[0] != "rent" {
		t.Fatalf("expected rent sent first, got %v", api.sent)
	}

	// Server drops back to account menu with Pif active.
	tm.Process(&automation.LineContext{Stripped: "     Account: Bhang"})
	tm.Process(&automation.LineContext{Stripped: "     Active Character: Pif [ Level 102 Eldar Druid ]"})
	tm.Process(&automation.LineContext{Stripped: "Select an option: "})

	if len(api.sent) != 2 || api.sent[1] != "3 krug" {
		t.Fatalf("expected `3 krug` sent at menu, got %v", api.sent)
	}

	// Server updates menu with Krug active -> adapter should send `1` to enter realm!
	tm.Process(&automation.LineContext{Stripped: "     Account: Bhang"})
	tm.Process(&automation.LineContext{Stripped: "     Active Character: Krug [ Level 99 Giant Dreadlord ]"})
	tm.Process(&automation.LineContext{Stripped: "Select an option: "})

	if len(api.sent) != 3 || api.sent[2] != "1" {
		t.Fatalf("expected `1` sent once Krug is active, got %v", api.sent)
	}

	// Verify character roster row parsing.
	tm.Process(&automation.LineContext{Stripped: "51) Krug             Level 99 (6539h 3255m 3324s) Giant Dreadlord {Zeef 13}"})
	a.mu.RLock()
	got := append([]AccountChar(nil), a.accountChars...)
	a.mu.RUnlock()
	if len(got) != 1 || got[0].Name != "Krug" || got[0].Level != 99 || got[0].Group != "Zeef 13" {
		t.Fatalf("unexpected parsed AccountChar: %+v", got)
	}

	// Verify Char.Group {"grouped":false} clears stale group from previous character.
	a.OnGMCP("Char.Group", nil, map[string]any{
		"grouped": true,
		"members": []any{map[string]any{"name": "Pif", "class": "DRU", "health": 100}},
	})
	if len(a.Snapshot().Group) != 1 {
		t.Fatalf("expected 1 group member before solo login")
	}
	a.OnGMCP("Char.Group", nil, map[string]any{"grouped": false})
	if len(a.Snapshot().Group) != 0 {
		t.Fatalf("expected group cleared on grouped=false, got %+v", a.Snapshot().Group)
	}
}

func TestImmVnumNotParsedAsStackQuantity(t *testing.T) {
	a := New()
	a.OnLine("\x1b[1;35mThe Temple Plaza [ N S E W ]\x1b[0m", "The Temple Plaza [ N S E W ]")
	a.OnLine("\x1b[0;37mA large fountain carved from crimson-streaked marble is here. Vnum:[3137]\x1b[0m",
		"A large fountain carved from crimson-streaked marble is here. Vnum:[3137]")
	a.OnLine("\x1b[1;37mA pikeman is hovering here. [ hiding ] [2] Vnum:[45102]\x1b[0m",
		"A pikeman is hovering here. [ hiding ] [2] Vnum:[45102]")
	sr, ok := a.watcher.OnPrompt("3005", "The Temple Plaza", "Midgaard City", "City")
	if !ok {
		t.Fatalf("expected RoomWatcher parse")
	}
	if len(sr.Items) != 1 || sr.Items[0].Quantity != 1 {
		t.Fatalf("expected fountain qty=1 (ignoring Vnum:[3137]), got %+v", sr.Items)
	}
	if len(sr.Mobs) != 1 || sr.Mobs[0].Quantity != 2 {
		t.Fatalf("expected pikeman qty=2 (ignoring Vnum:[45102]), got %+v", sr.Mobs)
	}
}

func TestRebasedHeroBarTravelProgressRichGroupAndSellEvents(t *testing.T) {
	// GH#83: Hero bar hidden below level 50, at level >= 100, or when HeroTNL <= 0.
	if show, _, _ := rebasedHeroProgress(49, 1000, 2000); show {
		t.Fatalf("expected Hero bar hidden at L49")
	}
	if show, _, _ := rebasedHeroProgress(102, 26000, 0); show {
		t.Fatalf("expected Hero bar hidden at L102")
	}
	// GH#99: Rebased at L99 -> L100 (span = 25555 - 25200 = 355); HeroTNL=155 -> 200/355 earned!
	show, earned, span := rebasedHeroProgress(99, 25400, 155)
	if !show || earned != 200 || span != 355 {
		t.Fatalf("rebasedHeroProgress(99, 25400, 155) = (%v, %d, %d), want (true, 200, 355)", show, earned, span)
	}

	// GH#70 + GH#86 + GH#101: travel progress bar + events, rich TrueColor group panel, sell/haggle events.
	w := atlas.NewWorld("kallisti", nil)
	w.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3001", Name: "Temple", Exits: map[string]atlas.Exit{"south": {FromVnum: "3001", Direction: "south", ToVnum: "3005"}}})
	w.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3005", Name: "Temple Plaza", Exits: map[string]atlas.Exit{"south": {FromVnum: "3005", Direction: "south", ToVnum: "3014"}}})
	w.UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3014", Name: "Market Square"})

	a := New()
	api := &testSessionAPI{w: w, triggers: automation.NewTriggerManager()}
	a.InitSession(api)
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Krug"})
	a.OnGMCP("Char.Base", nil, map[string]any{"level": 99, "class": "Dreadlord", "race": "Giant"})
	a.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 5000, "maxhp": 6000, "mana": 2000, "maxmana": 3000, "stamina": 1500, "maxstamina": 2000})
	a.OnGMCP("Char.Experience", nil, map[string]any{"hero_points": 25400, "hero_points_tnl": 155})
	a.OnGMCP("Char.Group", nil, map[string]any{
		"grouped": true, "level": 99,
		"members": []any{
			map[string]any{"name": "Pif", "health": 95, "stamina": 80, "is_leader": "1", "with_leader": "1"},
			map[string]any{"name": "Bif", "health": 60, "stamina": 45, "is_leader": "0", "with_leader": "0"},
		},
	})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "3001", "name": "Temple", "area": "Midgaard City"})

	left := a.RenderLeftPanel(26)
	if !strings.Contains(left, "HR") || !strings.Contains(left, "\x1b[38;2;") || !strings.Contains(left, "◆") || !strings.Contains(left, "!") {
		t.Fatalf("expected TrueColor Hero bar + rich group badges in left panel, got:\n%s", left)
	}

	var gotoCmd *automation.Command
	for _, c := range api.cmds {
		if c.Name == "goto" {
			gotoCmd = c
			break
		}
	}
	if err := gotoCmd.Handler("3014"); err != nil {
		t.Fatalf("#goto 3014: %v", err)
	}
	right := a.RenderRightPanel(26)
	if !strings.Contains(right, "Travel") || !strings.Contains(right, "Market Square") || !strings.Contains(right, "0/2") {
		t.Fatalf("expected Travel progress bar in right panel, got:\n%s", right)
	}
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "3005", "name": "Temple Plaza"})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "3014", "name": "Market Square"})
	time.Sleep(30 * time.Millisecond)

	// Shop sell + haggle sequence -> emits kallisti.sell event!
	a.OnLine("", "You haggle to increase the price by 4200 coins.")
	a.OnLine("", "The Bone Buyer tells you, 'Here is 47120 gold coins for that!'")
	a.OnLine("", "The Bone Buyer now has some divine carved bone.")

	api.mu.Lock()
	evs := append([]dispatchedEvent(nil), api.events...)
	api.mu.Unlock()
	seen := map[string]bool{}
	var sellData map[string]any
	for _, e := range evs {
		seen[e.name] = true
		if e.name == "kallisti.sell" {
			sellData, _ = e.data.(map[string]any)
		}
	}
	for _, want := range []string{"travel.start", "travel.progress", "travel.done", "kallisti.sell"} {
		if !seen[want] {
			t.Fatalf("expected event %q, got events=%+v", want, evs)
		}
	}
	if sellData == nil || sellData["gold"] != int64(47120) || sellData["haggle"] != int64(4200) {
		t.Fatalf("unexpected kallisti.sell payload: %+v", sellData)
	}
}

func TestAutoReconnectReLogsInAndPreservesCharacter(t *testing.T) {
	t.Setenv("TEST_RECONN_PW", "reconn-secret-pw")
	tm := automation.NewTriggerManager()
	api := &testSessionAPI{
		w:        atlas.NewWorld("kallisti", nil),
		triggers: tm,
		cfg: config.SessionConfig{
			AccountName:   "bhang",
			CharacterName: "pif",
			PasswordEnv:   "TEST_RECONN_PW",
		},
	}
	a := New()
	a.InitSession(api)

	// Simulate being in-game as Krug (different from default CharacterName "pif").
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Krug"})
	a.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 6539, "maxhp": 6539})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "60252", "name": "An alcove"})
	tm.Process(&automation.LineContext{Stripped: "Welcome to the legendary lands of Kallisti."})

	// Disconnect resets in-game & enteredOnce state while remembering Krug.
	a.OnDisconnect()

	// Auto-reconnect arrives at fresh login prompt -> MUST send account, password, dismiss MOTD,
	// ignore empty menu Room.Info (num="", name=""), and enter as Krug!
	tm.Process(&automation.LineContext{Stripped: "Enter your account name. If you do not have an account, just enter a new"})
	tm.Process(&automation.LineContext{Stripped: "Please enter your account password (or just press <ENTER> to abort login):"})
	tm.Process(&automation.LineContext{Stripped: "                      Have fun, and tell a friend about us!"})
	// Real Kallisti sends an empty Room.Info + position=Menu right before the account menu banner.
	a.OnGMCP("Char.Status", nil, map[string]any{"position": "Menu"})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "", "name": "", "area": ""})
	tm.Process(&automation.LineContext{Stripped: "     Account: Bhang"})
	tm.Process(&automation.LineContext{Stripped: "     Active Character: Krug [ Level 99 Giant Dreadlord ]"})
	tm.Process(&automation.LineContext{Stripped: "Select an option: "})

	if len(api.sent) != 2 || api.sent[0] != "bhang" || api.sent[1] != "1" {
		t.Fatalf("expected auto-relogin to send [bhang, 1], got %v", api.sent)
	}
	if len(api.secrets) != 2 || api.secrets[0] != "reconn-secret-pw" || api.secrets[1] != "" {
		t.Fatalf("expected password + MOTD-return secrets, got %v", api.secrets)
	}
}

func TestNegativeExperienceTNLPreserved(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Experience", nil, map[string]any{
		"experience":     int64(45040399),
		"experience_tnl": int64(-40399),
	})
	st := a.Snapshot()
	if st.XPTNL != -40399 {
		t.Fatalf("GMCP negative experience_tnl wrapped: got %d, want -40399", st.XPTNL)
	}

	a2 := New()
	a2.OnMSDP("EXPERIENCE_TNL", "-125000")
	if got := a2.Snapshot().XPTNL; got != -125000 {
		t.Fatalf("MSDP negative EXPERIENCE_TNL wrapped: got %d, want -125000", got)
	}
}

func TestSkillAndProficiencyPointsDisplay(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Pugh"})
	a.OnGMCP("Char.Base", nil, map[string]any{"race": "Werewolf", "class": "Dreadlord", "level": 60})
	// GMCP Char.Worth sends GET_PRACTICES (proficiency points) as "practice".
	a.OnGMCP("Char.Worth", nil, map[string]any{
		"gold":         int64(0),
		"bank_gold":    int64(327271455),
		"qpoints":      int64(0),
		"bank_qpoints": int64(124),
		"practice":     1,
	})
	st := a.Snapshot()
	if !st.HasProfPts || st.ProfPts != 1 {
		t.Fatalf("expected ProfPts=1 from GMCP Char.Worth.practice, got %+v", st)
	}
	if st.HasSkillPts {
		t.Fatalf("expected HasSkillPts=false before score/skill_points, got %d", st.SkillPts)
	}

	// Score line populates SkillPts alongside ProfPts.
	a.OnLine("", "Int :  13 / 16             Skill Points:      29          To Level:  -11433058")
	a.OnLine("", "Wis :  17 / 19             Proficiency Pts:    6          Gold:              0")
	st = a.Snapshot()
	if !st.HasSkillPts || st.SkillPts != 29 || !st.HasProfPts || st.ProfPts != 6 {
		t.Fatalf("expected SkillPts=29 ProfPts=6 after score, got SkillPts=%d(%v) ProfPts=%d(%v)",
			st.SkillPts, st.HasSkillPts, st.ProfPts, st.HasProfPts)
	}

	// Left panel must render both SkP and Prf.
	panel := a.RenderLeftPanel(28)
	if !strings.Contains(panel, "SkP:") || !strings.Contains(panel, "29") ||
		!strings.Contains(panel, "Prf:") || !strings.Contains(panel, "6") {
		t.Fatalf("expected SkP: 29 and Prf: 6 in RenderLeftPanel, got:\n%s", panel)
	}

	// Future GMCP Char.Worth.skill_points & MSDP PRACTICE both work.
	a.OnGMCP("Char.Worth", nil, map[string]any{"skill_points": 31, "practice": 7})
	if st := a.Snapshot(); st.SkillPts != 31 || st.ProfPts != 7 {
		t.Fatalf("expected GMCP skill_points=31 practice=7, got %d/%d", st.SkillPts, st.ProfPts)
	}
	a2 := New()
	a2.OnMSDP("PRACTICE", "14")
	if st := a2.Snapshot(); !st.HasSkillPts || st.SkillPts != 14 {
		t.Fatalf("expected MSDP PRACTICE -> SkillPts=14, got %d(%v)", st.SkillPts, st.HasSkillPts)
	}
}

func TestGroupRowAlignmentAndTrack(t *testing.T) {
	ansiRe := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	rows := []string{
		renderGroupMemberRow(GroupMember{Name: "Bif", Health: 97, Stamina: 100, WithLeader: true}, 24),
		renderGroupMemberRow(GroupMember{Name: "Cif", Health: 100, Stamina: 100, WithLeader: true}, 24),
		renderGroupMemberRow(GroupMember{Name: "Pif", Health: 95, Stamina: 64, WithLeader: true, IsLeader: true}, 24),
	}
	wantLen := len([]rune(ansiRe.ReplaceAllString(rows[0], "")))
	for i, r := range rows {
		plain := ansiRe.ReplaceAllString(r, "")
		if got := len([]rune(plain)); got != wantLen {
			t.Fatalf("row %d rune width mismatch: got %d (%q), want %d", i, got, plain, wantLen)
		}
	}
	// Partial-fill row (97%) must include dark track background on the fractional cell so the bar stays rectangular.
	if !strings.Contains(rows[0], "\x1b[48;2;28;34;52m") {
		t.Fatalf("expected dark track background on partial bar, got %q", rows[0])
	}
}

func TestVirtualUnknownAreaDoesNotSpawnUnknownOdometer(t *testing.T) {
	a := New()
	w := atlas.NewWorld("kallisti", nil)
	a.InitSession(&testSessionAPI{w: w, triggers: automation.NewTriggerManager()})
	a.OnGMCP("Char.Experience", nil, map[string]any{"experience": int64(1000000)})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "3001", "name": "Temple", "area": "Midgaard City"})
	// Enter Catalaunia: server sends area="Unknown", num="?" on every room!
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field"})
	a.OnGMCP("Room.Info", nil, map[string]any{"num": "?", "name": "On the Catalaunian Fields", "area": "Unknown", "terrain": "Field"})
	for _, m := range a.odometer.Recent(5) {
		if strings.EqualFold(m.Mission, "Unknown") {
			t.Fatalf("odometer should never record 'Unknown' for virtual rooms, got %+v", a.odometer.Recent(5))
		}
	}
}

func TestRightPanelStableHeightInAndOutOfCombat(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Pif"})
	a.OnGMCP("Char.Status", nil, map[string]any{"position": "Fighting", "stance": "Defensive", "alignment": 264})
	idleLines := strings.Count(a.RenderRightPanel(28), "\n")

	a.OnGMCP("Char.Combat", nil, map[string]any{
		"fighting": true, "opponent": "an archer", "level": 95, "hp": 60, "maxhp": 100,
	})
	combatLines := strings.Count(a.RenderRightPanel(28), "\n")
	if idleLines != combatLines {
		t.Fatalf("right panel height jumped between idle (%d lines) and combat (%d lines)", idleLines, combatLines)
	}
}

func TestRenderLeftPanelMetaCostsAndAutoRefresh(t *testing.T) {
	a := New()
	api := &testSessionAPI{w: atlas.NewWorld("kallisti", nil), triggers: automation.NewTriggerManager()}
	a.InitSession(api)

	// Login / Char.Base should automatically request Char.Meta.Get.
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Pif"})
	a.OnGMCP("Char.Base", nil, map[string]any{"class": "Druid", "race": "eldar", "level": 102})
	a.OnGMCP("Char.Experience", nil, map[string]any{"experience": int64(2574000000), "hero_points": int64(49923)})
	a.OnGMCP("Char.Group", nil, map[string]any{
		"grouped": true, "level": 102,
		"members": []any{
			map[string]any{"name": "Pif", "health": 100, "stamina": 100, "is_leader": 1, "with_leader": 1},
		},
	})

	metaReqCount := func() int {
		api.mu.Lock()
		defer api.mu.Unlock()
		n := 0
		for _, ev := range api.events {
			if ev.name == "send_gmcp:Char.Meta.Get" {
				n++
			}
		}
		return n
	}
	if metaReqCount() == 0 {
		t.Fatalf("expected Char.Meta.Get request on login Char.Base, got 0")
	}

	// Deliver Pif's live Char.Meta quotes: MP (563M/h) beats HP (567M/h) and SP (569M/h), while SP is affordable!
	a.OnGMCP("Char.Meta", nil, map[string]any{
		"min_level": 20, "pools_blocked": false, "max_stat_sessions": 0,
		"pools": map[string]any{
			"hp":      map[string]any{"xp": int64(4307461298), "gold": int64(950000), "gain_min": 3, "gain_max": 5},
			"mana":    map[string]any{"xp": int64(6615757524), "gold": int64(950000), "gain_min": 4, "gain_max": 6},
			"stamina": map[string]any{"xp": int64(2161183868), "gold": int64(950000), "gain_min": 3, "gain_max": 5},
		},
		"stats": map[string]any{
			"str": map[string]any{"xp": int64(126341503), "gold": int64(900000), "current": 64, "max": 64},
		},
	})

	ansiRe := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	plain := ansiRe.ReplaceAllString(a.RenderLeftPanel(28), "")
	metaPos := strings.Index(plain, "Meta")
	groupPos := strings.Index(plain, "Group (L102)")
	if metaPos < 0 || groupPos < 0 || metaPos >= groupPos {
		t.Fatalf("expected Meta section above Group (L102), metaPos=%d groupPos=%d\n%s", metaPos, groupPos, plain)
	}
	if !strings.Contains(plain, "★ MP") {
		t.Fatalf("expected MP highlighted as most efficient buy (★ MP), got:\n%s", plain)
	}
	if !strings.Contains(plain, "SP") || !strings.Contains(plain, "✓") {
		t.Fatalf("expected affordable SP marked with ✓, got:\n%s", plain)
	}

	// Simulate buying a meta (XP drops + Hero Points increase) after debounce window -> refreshes Char.Meta.Get!
	a.mu.Lock()
	a.lastMetaReqAt = time.Now().Add(-5 * time.Second)
	a.mu.Unlock()
	before := metaReqCount()
	a.OnGMCP("Char.Experience", nil, map[string]any{"experience": int64(412000000), "hero_points": int64(49927)})
	if metaReqCount() <= before {
		t.Fatalf("expected Char.Meta.Get refresh after meta XP spend / Hero Points gain")
	}
}

func TestMetaSection_PrefersCONOverINTForDreadlord(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Base", nil, map[string]any{"level": 65, "class": "Dreadlord"})
	a.OnGMCP("Char.Experience", nil, map[string]any{"experience": int64(140000000), "hero_points": int64(11605)})
	a.OnGMCP("Char.Meta", nil, map[string]any{
		"min_level": 20, "pools_blocked": false, "max_stat_sessions": 9,
		"pools": map[string]any{
			"hp":      map[string]any{"xp": int64(3826869), "gold": int64(113750), "gain_min": 4, "gain_max": 8},
			"mana":    map[string]any{"xp": int64(1065784), "gold": int64(113750), "gain_min": 2, "gain_max": 4},
			"stamina": map[string]any{"xp": int64(2213184), "gold": int64(113750), "gain_min": 3, "gain_max": 6},
		},
		"stats": map[string]any{
			"con": map[string]any{"xp": int64(1196157), "gold": int64(175000), "current": 22, "max": 26},
			"dex": map[string]any{"xp": int64(540553), "gold": int64(175000), "current": 14, "max": 22},
			"int": map[string]any{"xp": int64(409836), "gold": int64(175000), "current": 11, "max": 16},
			"str": map[string]any{"xp": int64(1196157), "gold": int64(157500), "current": 22, "max": 30},
			"wis": map[string]any{"xp": int64(881362), "gold": int64(175000), "current": 19, "max": 19},
		},
	})

	ansiRe := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	plain := ansiRe.ReplaceAllString(a.RenderLeftPanel(28), "")
	// CON 22->23 gives +10 flat + 12 HP*2.30 + 1 SP*1.50 = 39.1 hero (~30.6K/h), beating INT (41.0K/h) & STR (119.6K/h)!
	if !strings.Contains(plain, "★ CON") {
		t.Fatalf("expected CON highlighted as best stat buy (★ CON), got:\n%s", plain)
	}
	if !strings.Contains(plain, "30.6K/h") {
		t.Fatalf("expected CON efficiency 30.6K/h, got:\n%s", plain)
	}

	// Once CON/INT/DEX/WIS are capped, STR should still be evaluated and shown!
	a.OnGMCP("Char.Meta", nil, map[string]any{
		"min_level": 20, "pools_blocked": false, "max_stat_sessions": 9,
		"pools": map[string]any{
			"hp":      map[string]any{"xp": int64(3826869), "gold": int64(113750), "gain_min": 4, "gain_max": 8},
			"mana":    map[string]any{"xp": int64(1065784), "gold": int64(113750), "gain_min": 2, "gain_max": 4},
			"stamina": map[string]any{"xp": int64(2213184), "gold": int64(113750), "gain_min": 3, "gain_max": 6},
		},
		"stats": map[string]any{
			"con": map[string]any{"xp": int64(1196157), "gold": int64(175000), "current": 26, "max": 26},
			"dex": map[string]any{"xp": int64(540553), "gold": int64(175000), "current": 22, "max": 22},
			"int": map[string]any{"xp": int64(409836), "gold": int64(175000), "current": 16, "max": 16},
			"str": map[string]any{"xp": int64(1196157), "gold": int64(157500), "current": 22, "max": 30},
			"wis": map[string]any{"xp": int64(881362), "gold": int64(175000), "current": 19, "max": 19},
		},
	})
	plain2 := ansiRe.ReplaceAllString(a.RenderLeftPanel(28), "")
	if !strings.Contains(plain2, "★ STR") || !strings.Contains(plain2, "119.6K/h") {
		t.Fatalf("expected STR highlighted when only STR remains uncapped, got:\n%s", plain2)
	}
}

func TestHiddenExitPreservedAndClosedDoorBackfilled(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	a := New()
	a.InitSession(&testSessionAPI{w: w})

	// 1. Hidden exit ([894] Pantry -> down -> [896] A Wine Cellar): Room.Info omits `down`.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "894", "name": "Pantry", "area": "North Pole", "terrain": "Inside",
		"exits": map[string]any{"north": "893"},
	})
	a.OnCommandSent("d")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "896", "name": "A Wine Cellar", "area": "North Pole", "terrain": "Inside",
		"exits": map[string]any{"up": "894"},
	})
	r894, ok := w.GetRoom("894")
	if !ok || r894.Exits["down"].ToVnum != "896" {
		t.Fatalf("expected learned hidden down exit 894->896, got %+v", r894.Exits)
	}

	// Revisiting 894 (where Room.Info still omits hidden `down`) must preserve the learned hidden exit!
	a.OnCommandSent("u")
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "894", "name": "Pantry", "area": "North Pole", "terrain": "Inside",
		"exits": map[string]any{"north": "893"},
	})
	r894, _ = w.GetRoom("894")
	if r894.Exits["down"].ToVnum != "896" {
		t.Fatalf("expected hidden down exit 894->896 preserved on revisit, got %+v", r894.Exits)
	}

	// 2. Closed door ([878] south="C") -> visiting [879] (north="878") back-fills 878's south ToVnum="879"!
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "878", "name": "The War Room", "area": "North Pole", "terrain": "Inside",
		"exits": map[string]any{"north": "877", "south": "C"},
	})
	r878, _ := w.GetRoom("878")
	if !r878.Exits["south"].Closes || r878.Exits["south"].ToVnum != "" {
		t.Fatalf("expected closed unlinked south exit on 878 initially, got %+v", r878.Exits["south"])
	}
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "879", "name": "The Grinch's Chamber", "area": "North Pole", "terrain": "Inside",
		"exits": map[string]any{"north": "878"},
	})
	r878, _ = w.GetRoom("878")
	if r878.Exits["south"].ToVnum != "879" || !r878.Exits["south"].Closes {
		t.Fatalf("expected 878 south door back-filled to 879 with Closes=true, got %+v", r878.Exits["south"])
	}
}

func TestRenderLeftPanelMountDualGauge(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Vitals", nil, map[string]any{
		"hp": 9600, "maxhp": 9600, "mana": 8000, "maxmana": 10000, "stamina": 5000, "maxstamina": 5000,
	})
	a.OnGMCP("Char.Mount", nil, map[string]any{
		"mounted": true, "name": "the fire drake",
		"health": 15000, "maxhealth": 20000, // 75%
		"stamina": 1800, "maxstamina": 2000, // 90%
	})

	ansiRe := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	plain := ansiRe.ReplaceAllString(a.RenderLeftPanel(28), "")

	var hpLine, mtLine string
	for _, line := range strings.Split(plain, "\n") {
		if strings.HasPrefix(line, "HP ") {
			hpLine = line
		}
		if strings.HasPrefix(line, "MT ") {
			mtLine = line
		}
	}
	if mtLine == "" {
		t.Fatalf("expected MT line in RenderLeftPanel, got:\n%s", plain)
	}
	if !strings.Contains(mtLine, "75%") || !strings.Contains(mtLine, "90%") {
		t.Fatalf("expected MT line to show both HP (75%%) and SP (90%%), got %q", mtLine)
	}
	if len([]rune(mtLine)) != len([]rune(hpLine)) {
		t.Fatalf("expected MT line width (%d) to match HP line width (%d):\nHP: %q\nMT: %q",
			len([]rune(mtLine)), len([]rune(hpLine)), hpLine, mtLine)
	}
}

func TestDoorKeywordLearnedAndPersistedInAtlas(t *testing.T) {
	w := atlas.NewWorld("kallisti", nil)
	defer w.Close()

	api := &testSessionAPI{w: w, triggers: automation.NewTriggerManager()}
	a := New()
	a.InitSession(api)

	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "5001", "name": "Gatehouse", "area": "Keep", "terrain": "City",
		"exits": map[string]any{"west": "C"},
	})
	// Simulate server closed-door message triggering kallisti_learn_door_keyword
	line := "The gate to the west seems to be closed."
	if hits := api.triggers.Process(&automation.LineContext{Stripped: line, Raw: line}); hits == 0 {
		t.Fatalf("expected kallisti_learn_door_keyword trigger to match %q", line)
	}
	r, ok := w.GetRoom("5001")
	if !ok || r.Exits["west"].Door != "gate" || !r.Exits["west"].Closes {
		t.Fatalf("expected west door='gate' Closes=true on 5001, got %+v", r.Exits["west"])
	}

	// Visiting the other side (5002 -> east=5001) should back-fill ToVnum AND propagate Door="gate" to 5002's east exit!
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "5002", "name": "Courtyard", "area": "Keep", "terrain": "City",
		"exits": map[string]any{"east": "5001"},
	})
	r5001, _ := w.GetRoom("5001")
	r5002, _ := w.GetRoom("5002")
	if r5001.Exits["west"].ToVnum != "5002" || r5001.Exits["west"].Door != "gate" {
		t.Fatalf("expected 5001 west -> 5002 door='gate', got %+v", r5001.Exits["west"])
	}
	if r5002.Exits["east"].Door != "gate" {
		t.Fatalf("expected 5002 east to inherit door='gate', got %+v", r5002.Exits["east"])
	}
	cmds := r5001.Exits["west"].EffectiveCommands()
	if len(cmds) != 2 || cmds[0] != "open gate west" || cmds[1] != "west" {
		t.Fatalf("expected EffectiveCommands=['open gate west', 'west'], got %v", cmds)
	}

	// Verify up/down (`above`/`below`) door keywords too
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "5003", "name": "Back Room", "area": "Keep", "terrain": "Inside",
		"exits": map[string]any{"down": "C"},
	})
	downLine := "The crate below seems to be closed."
	if hits := api.triggers.Process(&automation.LineContext{Stripped: downLine, Raw: downLine}); hits == 0 {
		t.Fatalf("expected trigger to match %q", downLine)
	}
	r5003, _ := w.GetRoom("5003")
	if r5003.Exits["down"].Door != "crate" || !r5003.Exits["down"].Closes {
		t.Fatalf("expected 5003 down door='crate' Closes=true, got %+v", r5003.Exits["down"])
	}

	// Verify multi-word door phrases (from k5 fname_subunders e.g. "wooden_door" -> "wooden door")
	// normalize to single-word keywords so `open door east` doesn't split across two_object_arguments.
	a.OnGMCP("Room.Info", nil, map[string]any{
		"num": "5004", "name": "Hallway", "area": "Keep", "terrain": "Inside",
		"exits": map[string]any{"east": "C"},
	})
	woodLine := "The wooden door to the east seems to be closed."
	if hits := api.triggers.Process(&automation.LineContext{Stripped: woodLine, Raw: woodLine}); hits == 0 {
		t.Fatalf("expected trigger to match %q", woodLine)
	}
	r5004, _ := w.GetRoom("5004")
	if r5004.Exits["east"].Door != "door" || !r5004.Exits["east"].Closes {
		t.Fatalf("expected 5004 east door='door' Closes=true, got %+v", r5004.Exits["east"])
	}
	woodCmds := r5004.Exits["east"].EffectiveCommands()
	if len(woodCmds) != 2 || woodCmds[0] != "open door east" || woodCmds[1] != "east" {
		t.Fatalf("expected EffectiveCommands=['open door east', 'east'], got %v", woodCmds)
	}
	// Legacy multi-word Door stored in Atlas should also normalize cleanly in EffectiveCommands().
	legacy := atlas.Exit{Direction: "north", Door: "Moonlit Gates", Closes: true}
	if got := legacy.EffectiveCommands(); len(got) != 2 || got[0] != "open gates north" {
		t.Fatalf("expected legacy multi-word door to normalize to 'open gates north', got %v", got)
	}
}

func TestCharCarryOnCharacterPanel(t *testing.T) {
	a := New()
	a.OnGMCP("Char.Name", nil, map[string]any{"name": "Pif", "race": "Eldar", "class": "Druid", "level": 102})
	a.OnGMCP("Char.Carry", nil, map[string]any{"items": 15, "max_items": 63, "weight": 956, "max_weight": 2165})

	st := a.Snapshot()
	if !st.HasCarry || st.CarryItems != 15 || st.CarryMaxItems != 63 || st.CarryWeight != 956 || st.CarryMaxWeight != 2165 {
		t.Fatalf("unexpected carry state: %+v", st)
	}

	panel := a.RenderLeftPanel(28)
	if !strings.Contains(panel, "Inv:") || !strings.Contains(panel, "15/63") || !strings.Contains(panel, "956/2165") {
		t.Fatalf("expected Character panel to render Inv 15/63 and Wt 956/2165, got:\n%s", panel)
	}
}
