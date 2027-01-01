package tui

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
	"github.com/perlsaiyan/abacura/abacura-go/internal/updater"
)

func TestAppModelTypingAndLayoutFit(t *testing.T) {
	sizes := []struct{ w, h int }{
		{60, 18},
		{80, 24},
		{100, 30},
		{140, 45},
	}

	for _, sz := range sizes {
		cfg := config.DefaultConfig()
		cfg.Global.LogDir = ""
		cfg.Global.ScriptDirs = nil

		mgr := engine.NewManager(cfg, nil, nil)
		mgr.CreateSession("alt", config.SessionConfig{MUD: "generic"})
		m := NewAppModel(mgr)
		m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})

		// Toggle comms, AI drawer, and split mode to verify every panel combination fits.
		for _, toggle := range []tea.KeyPressMsg{
			{Code: tea.KeyF4},
			{Code: tea.KeyF5},
			{Code: tea.KeyF6},
		} {
			m.Update(toggle)
		}

		for _, r := range "#connect" {
			m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		if got := m.input.Value(); got != "#connect" {
			t.Fatalf("[%dx%d] expected input '#connect', got %q", sz.w, sz.h, got)
		}

		v := m.View()
		if h := lipgloss.Height(v.Content); h > sz.h {
			t.Errorf("[%dx%d] View overflowed height: got %d lines (want <= %d)", sz.w, sz.h, h, sz.h)
		}
		if !strings.Contains(v.Content, "#connect") {
			t.Errorf("[%dx%d] typed text '#connect' not visible in rendered View()", sz.w, sz.h)
		}

		// Verify pressing Enter returns an async Cmd (never runs synchronously in Update)
		// and executes cleanly.
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatalf("[%dx%d] expected Enter to return async tea.Cmd", sz.w, sz.h)
		}
		if m.input.Value() != "" {
			t.Fatalf("[%dx%d] expected input to reset after Enter", sz.w, sz.h)
		}
		_ = cmd()

		// Ctrl+C clears non-empty input, then quits on empty input.
		m.input.SetValue("oops")
		_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if m.input.Value() != "" || cmd != nil {
			t.Fatalf("[%dx%d] expected first Ctrl+C to clear input without quitting", sz.w, sz.h)
		}
		_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if cmd == nil {
			t.Fatalf("[%dx%d] expected Ctrl+C on empty input to quit", sz.w, sz.h)
		}
		mgr.Shutdown()
	}
}

func TestNewSessionRendersImmediatelyWithoutResize(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	// Initial terminal size arrives at startup on "null".
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	// Later, user runs #connect lok ... which creates & switches to "lok" with NO resize event.
	mgr.CreateSession("lok", config.SessionConfig{MUD: "generic"})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventSessionCreated, Session: "lok"}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventSessionSwitch, Session: "lok"}})
	m.Update(EngineMsg{Event: engine.UIEvent{
		Kind:     engine.UIEventLine,
		Session:  "lok",
		Raw:      "Welcome to Legends of Kallisti!",
		Stripped: "Welcome to Legends of Kallisti!",
	}})

	v := m.View()
	if !strings.Contains(v.Content, "Welcome to Legends of Kallisti!") {
		t.Fatalf("new session text did not render before a window resize!\nView:\n%s", v.Content)
	}
}

func TestDraggableSidebarsResize(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	origLeft := m.leftWidth
	// Click on left sidebar's right border (origLeft-1) and drag right to column 39.
	m.Update(tea.MouseClickMsg(tea.Mouse{X: origLeft - 1, Y: 10, Button: tea.MouseLeft}))
	if m.dragTarget != "left" {
		t.Fatalf("expected dragTarget='left', got %q", m.dragTarget)
	}
	m.Update(tea.MouseMotionMsg(tea.Mouse{X: 39, Y: 10, Button: tea.MouseLeft}))
	if m.leftWidth != 40 {
		t.Fatalf("expected leftWidth resized to 40, got %d", m.leftWidth)
	}
	m.Update(tea.MouseReleaseMsg(tea.Mouse{X: 39, Y: 10, Button: tea.MouseLeft}))
	if m.dragTarget != "" {
		t.Fatalf("expected dragTarget cleared on release")
	}

	// Test vertically dragging the minimap divider inside the right sidebar.
	leftW, rightW, aiW := m.sidebarWidths()
	centerW := m.width - leftW - rightW - aiW
	rightCenterX := leftW + centerW + rightW/2
	dividerY := 1 + 2 + m.mapHeight // tabBar(1) + border+title(2) + mapHeight(12) = 15
	m.Update(tea.MouseClickMsg(tea.Mouse{X: rightCenterX, Y: dividerY, Button: tea.MouseLeft}))
	if m.dragTarget != "map" {
		t.Fatalf("expected dragTarget='map', got %q", m.dragTarget)
	}
	m.Update(tea.MouseMotionMsg(tea.Mouse{X: rightCenterX, Y: dividerY + 6, Button: tea.MouseLeft}))
	if m.mapHeight != 18 {
		t.Fatalf("expected mapHeight resized to 18, got %d", m.mapHeight)
	}
	m.Update(tea.MouseReleaseMsg(tea.Mouse{X: rightCenterX, Y: dividerY + 6, Button: tea.MouseLeft}))
	if m.dragTarget != "" {
		t.Fatalf("expected dragTarget cleared after map resize")
	}
}

func TestLayoutPersistenceAndTileMapOverlay(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	store, err := storage.Open(":memory:", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := engine.NewManager(cfg, store, nil)
	defer mgr.Shutdown()

	ses := mgr.CreateSession("lok", config.SessionConfig{MUD: "kallisti"})
	ses.World().UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3001", Name: "Market Square", Terrain: "City"})

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 42})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventSessionSwitch, Session: "lok"}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventStateChange, Session: "lok", Connected: true, Vitals: mud.GenericVitals{RoomVnum: "3001", RoomName: "Market Square"}}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventMapStyle, Session: "lok", MapStyle: atlas.MapStyleTiles}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventTileZoom, Session: "lok", TileZoom: 32}})

	// Verify native tea.Image attached in sidebar view.
	v := m.View()
	if len(v.Images) != 1 || v.Images[0].Image == nil {
		t.Fatalf("expected 1 native tea.Image in sidebar tile mode, got %d", len(v.Images))
	}

	// Verify F8 big map modal also renders native tea.Image, enables mouse mode, and supports clicking rooms!
	m.Update(tea.KeyPressMsg{Code: tea.KeyF8})
	mv := m.View()
	if len(mv.Images) != 1 {
		t.Fatalf("expected 1 native tea.Image in F8 big map tile mode, got %d", len(mv.Images))
	}
	if mv.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("expected F8 big map to enable MouseModeCellMotion, got %v", mv.MouseMode)
	}
	// Click dead center of the F8 big map (room 3001 is centered).
	mapW := m.width - 4
	mapH := m.height - 5
	m.Update(tea.MouseClickMsg(tea.Mouse{X: 2 + mapW/2, Y: 2 + mapH/2, Button: tea.MouseLeft}))
	if m.bigMapSelectVnum != "3001" || !strings.Contains(m.bigMapStatus, "3001") {
		t.Fatalf("expected clicking center of F8 big map to select room 3001, got vnum=%q status=%q", m.bigMapSelectVnum, m.bigMapStatus)
	}

	// Create a brand new AppModel against the same SQLite store and verify layout restored!
	m2 := NewAppModel(mgr)
	if m2.tileZoom != 32 || m2.defaultMapStyle != atlas.MapStyleTiles {
		t.Fatalf("expected persisted tileZoom=32 & MapStyleTiles, got zoom=%d style=%q", m2.tileZoom, m2.defaultMapStyle)
	}
}

func TestTabCompleteClickableTabsAndAIStream(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	mgr.CreateSession("kensho", config.SessionConfig{MUD: "kallisti"})
	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	_ = m.View() // populates tabBoxes

	// 1. Click second tab ("kensho") on row 0.
	if len(m.tabBoxes) < 2 {
		t.Fatalf("expected at least 2 tabBoxes, got %d", len(m.tabBoxes))
	}
	tb := m.tabBoxes[1]
	m.Update(tea.MouseClickMsg(tea.Mouse{X: tb.startX + 1, Y: 0, Button: tea.MouseLeft}))
	if m.activeSession != "kensho" {
		t.Fatalf("expected clicking tab to switch to kensho, got %q", m.activeSession)
	}

	// 2. Tab autocomplete `#trav` -> `#travel`.
	m.input.SetValue("#trav")
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.input.Value() != "#travel" {
		t.Fatalf("expected Tab to complete '#trav' to '#travel', got %q", m.input.Value())
	}

	// 3. Alt+A toggles direct AI chat input mode + live streaming delta renders in AI drawer.
	m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModAlt})
	if !m.aiInput || m.input.Prompt != "AI ❯ " {
		t.Fatalf("expected Alt+A to enable direct AI chat mode")
	}
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventAIStreamDelta, Session: "kensho", StreamDelta: "Watch out for the orc!"}})
	v := m.View()
	if !strings.Contains(v.Content, "Watch out for the orc!") {
		t.Fatalf("expected streaming AI delta to appear in AI drawer")
	}
}

func TestSettingsModalSavesSessionAndSecretsCleanly(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	// Open F9 Settings modal.
	m.Update(tea.KeyPressMsg{Code: tea.KeyF9})
	if m.settingsModal == nil {
		t.Fatalf("expected F9 to open SettingsModal")
	}

	// Fill out a brand-new session + password and press Ctrl+S.
	m.settingsModal.setFieldText("name", "hero")
	m.settingsModal.setFieldText("host", "kallistimud.com")
	m.settingsModal.setFieldText("port", "4000")
	m.settingsModal.setFieldText("account", "myacct")
	m.settingsModal.setFieldText("character", "hero")
	m.settingsModal.setFieldText("password", "super-secret-pw")
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})

	// Verify saved to config.toml WITHOUT plaintext password, and secret stored in .env (0600).
	rawCfg, err := os.ReadFile(cfg.FilePath)
	if err != nil {
		t.Fatalf("expected config.toml written: %v", err)
	}
	if strings.Contains(string(rawCfg), "super-secret-pw") {
		t.Fatalf("plaintext password leaked into config.toml!")
	}
	if !strings.Contains(string(rawCfg), "myacct") {
		t.Fatalf("expected saved session account in config.toml:\n%s", string(rawCfg))
	}
	rawEnv, err := os.ReadFile(cfg.DotEnvPath())
	if err != nil || !strings.Contains(string(rawEnv), "ABACURA_HERO_PASSWORD") {
		t.Fatalf("expected password stored in .env, err=%v content=%q", err, string(rawEnv))
	}

	// Switch to Tab 2 (AI & MCP), save provider, verify Router hot-reloaded live!
	m.Update(tea.KeyPressMsg{Code: '2', Mod: tea.ModAlt})
	m.settingsModal.setFieldText("ai_model", "claude-sonnet-4-20250514")
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if len(mgr.AI.Router.ProviderNames()) == 0 {
		t.Fatalf("expected AI router hot-reloaded with configured provider")
	}

	// Verify rendered view fits inside terminal bounds and Esc closes cleanly.
	v := m.View()
	if h := lipgloss.Height(v.Content); h > 36 {
		t.Errorf("Settings modal overflowed height: got %d > 36", h)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.settingsModal != nil {
		t.Fatalf("expected Esc to close SettingsModal")
	}
}

func TestTileOverlayAntiScrollAndHeightClamp(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	ses := mgr.CreateSession("lok", config.SessionConfig{MUD: "kallisti"})
	ses.World().UpsertRoom(atlas.Room{MUD: "kallisti", Vnum: "3001", Name: "The Temple Of Midgaard", Terrain: "City"})

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 130, Height: 40})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventSessionSwitch, Session: "lok"}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventStateChange, Session: "lok", Connected: true, Vitals: mud.GenericVitals{RoomVnum: "3001", RoomName: "The Temple Of Midgaard"}}})
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventMapStyle, Session: "lok", MapStyle: atlas.MapStyleTiles}})

	// Feed 30 identical blank-ish lines into the center scroll pane so without anti-scroll
	// row stamping, ultraviolet's hard-scroll optimizer would match rows and shift Sixel/iTerm2 overlays.
	for i := 0; i < 30; i++ {
		m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventLine, Session: "lok", Raw: "same line"}})
	}

	v := m.View()
	lines := strings.Split(v.Content, "\n")
	if len(lines) > 40 {
		t.Fatalf("expected View height <= 40, got %d", len(lines))
	}
	if len(v.Images) != 1 {
		t.Fatalf("expected 1 tile image overlay, got %d", len(v.Images))
	}
	img := v.Images[0]
	seen := make(map[string]int)
	for y := img.Y; y < img.Y+img.Height && y < len(lines); y++ {
		if prev, dup := seen[lines[y]]; dup {
			t.Fatalf("row %d duplicates row %d in tile-overlay region (would trigger hard-scroll bleed!)", y, prev)
		}
		seen[lines[y]] = y
	}
}

func TestThemeManagerLiveSwitchAndViewColors(t *testing.T) {
	if th, ok := ResolveTheme("catppuccin-mocha"); !ok || th.Name != "mocha" || th.Base != "#1e1e2e" {
		t.Fatalf("ResolveTheme(catppuccin-mocha) = (%+v, %v)", th, ok)
	}
	if _, ok := ResolveTheme("nonexistent-theme"); ok {
		t.Fatalf("expected unknown theme to return ok=false")
	}

	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	// Default theme is Catppuccin Mocha -> View carries native Mocha BackgroundColor & ForegroundColor.
	if m.theme.Name != "mocha" {
		t.Fatalf("expected default theme mocha, got %q", m.theme.Name)
	}
	v := m.View()
	if v.BackgroundColor == nil || v.ForegroundColor == nil {
		t.Fatalf("expected mocha theme to set View BackgroundColor & ForegroundColor")
	}

	// Live switch to gruvbox persists to config.toml and updates View colors immediately.
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventThemeChange, Session: "null", ThemeName: "gruvbox"}})
	if m.theme.Name != "gruvbox" || mgr.Config.Global.Theme != "gruvbox" {
		t.Fatalf("expected theme switched to gruvbox, got model=%q cfg=%q", m.theme.Name, mgr.Config.Global.Theme)
	}

	// Live switch to terminal clears forced BackgroundColor/ForegroundColor (inherits host terminal).
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventThemeChange, Session: "null", ThemeName: "terminal"}})
	tv := m.View()
	if tv.BackgroundColor != nil || tv.ForegroundColor != nil {
		t.Fatalf("expected terminal theme to clear View BackgroundColor/ForegroundColor")
	}
}

func TestCommsPanelUnreadBadgeAndToggle(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	// Self-sent / silent comms appear in the log but do NOT bump unreadComms badge.
	m.Update(EngineMsg{Event: engine.UIEvent{
		Kind:        engine.UIEventComms,
		Session:     "null",
		Raw:         "[21:34] You yell 'Come out and fight!'",
		CommsSilent: true,
	}})
	sv := m.ensureView("null")
	if sv.unreadComms != 0 {
		t.Fatalf("expected silent/self comms not to bump unreadComms, got %d", sv.unreadComms)
	}

	// Receive incoming comms while F4 panel is closed -> unreadComms increments and badge appears in tab bar.
	m.Update(EngineMsg{Event: engine.UIEvent{
		Kind:    engine.UIEventComms,
		Session: "null",
		Raw:     "[21:35] <Gossip: Puff> 'hello world'",
	}})
	if sv.unreadComms != 1 {
		t.Fatalf("expected unreadComms=1, got %d", sv.unreadComms)
	}
	if !strings.Contains(m.renderTabBar(), "F4:Comms(+1)") {
		t.Fatalf("expected F4:Comms(+1) badge in tab bar, got %q", m.renderTabBar())
	}

	// Press F4 -> panel opens, unread clears, message renders in CommsBox.
	m.Update(tea.KeyPressMsg{Code: tea.KeyF4})
	if !m.showComms {
		t.Fatalf("expected showComms=true after F4")
	}
	if sv.unreadComms != 0 {
		t.Fatalf("expected unreadComms=0 after opening F4, got %d", sv.unreadComms)
	}
	bar := m.renderCommsBar(m.commsHeight())
	if !strings.Contains(bar, "Comms (F4)") || !strings.Contains(bar, "hello world") {
		t.Fatalf("expected comms bar header & message, got %q", bar)
	}
}

func TestEngineBatchMsgAndSidebarRenderCache(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	// Initial render populates both sidebar caches.
	_ = m.View()
	sv := m.ensureView("null")
	if sv.leftPaneCache == "" || sv.rightPaneCache == "" {
		t.Fatalf("expected initial View() to populate left and right sidebar caches")
	}
	origLeftKey := sv.leftPaneKey
	origRightKey := sv.rightPaneKey

	// Batch of scroll-only MUD lines must append all lines without invalidating sidebar caches.
	m.Update(EngineBatchMsg{Events: []engine.UIEvent{
		{Kind: engine.UIEventLine, Session: "null", Raw: "line 1"},
		{Kind: engine.UIEventLine, Session: "null", Raw: "line 2"},
		{Kind: engine.UIEventLine, Session: "null", Raw: "line 3"},
	}})
	_ = m.View()
	if sv.scroll.LineCount() < 3 {
		t.Fatalf("expected >=3 lines after EngineBatchMsg, got %d", sv.scroll.LineCount())
	}
	if sv.leftPaneKey != origLeftKey || sv.rightPaneKey != origRightKey {
		t.Fatalf("scroll-only lines must not invalidate sidebar cache keys")
	}

	// PanelsUpdated / StateChange must bump cache keys and re-render sidebars cleanly.
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventPanelsUpdated, Session: "null"}})
	_ = m.View()
	if sv.leftPaneKey == origLeftKey || sv.rightPaneKey == origRightKey {
		t.Fatalf("UIEventPanelsUpdated must invalidate sidebar cache keys")
	}
}

func TestCtrlFScrollbackSearchFlow(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	sv := m.ensureView("null")
	sv.scroll.Append("You extract some divine bone from a huskarl.")
	sv.scroll.Append("Just another line.")
	sv.scroll.Append("You extract some divine bone from a pikeman.")

	// Open search via Ctrl+F
	m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	if !m.searchMode {
		t.Fatalf("expected searchMode=true after Ctrl+F")
	}

	// Type "divine"
	for _, r := range "divine" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	cur, tot, errMsg := sv.scroll.SearchStatus()
	if errMsg != "" || cur != 2 || tot != 2 {
		t.Fatalf("expected 2/2 search matches, got cur=%d tot=%d err=%q", cur, tot, errMsg)
	}
	if !strings.Contains(m.renderSearchBar(), "2/2") {
		t.Fatalf("expected search bar to show 2/2, got %q", m.renderSearchBar())
	}

	// Enter steps to previous match (1/2)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, tot, _ = sv.scroll.SearchStatus()
	if cur != 1 || tot != 2 {
		t.Fatalf("expected 1/2 after Enter, got %d/%d", cur, tot)
	}

	// Esc closes search mode and clears highlights
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.searchMode {
		t.Fatalf("expected searchMode=false after Esc")
	}
	if _, tot, _ := sv.scroll.SearchStatus(); tot != 0 {
		t.Fatalf("expected search cleared after Esc, got tot=%d", tot)
	}
}

func TestAntiScrollPaddingBlocksHardScroll(t *testing.T) {
	// 1. Every blank character in antiScrollBlanks must occupy exactly 1 terminal cell.
	for i, ch := range antiScrollBlanks {
		if w := lipgloss.Width(ch); w != 1 {
			t.Fatalf("antiScrollBlanks[%d] (%U) has width %d, want 1", i, []rune(ch)[0], w)
		}
	}

	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	const W, H = 140, 44
	m.Update(tea.WindowSizeMsg{Width: W, Height: H})
	m.Update(tea.KeyPressMsg{Code: tea.KeyF4}) // open Comms bar above map!
	m.Update(EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventMapStyle, Session: "null", MapStyle: atlas.MapStyleTiles}})

	sv := m.ensureView("null")
	for i := 0; i < 60; i++ {
		sv.scroll.Append(fmt.Sprintf("Initial MUD combat line %03d: You hit an armored warhorse for %d damage.", i, 100+i))
	}
	for i := 0; i < 12; i++ {
		m.Update(EngineMsg{Event: engine.UIEvent{
			Kind:    engine.UIEventComms,
			Session: "null",
			Raw:     fmt.Sprintf("[18:00] <Gossip: Sanla> 'comms message #%02d'", i),
		}})
	}

	var out bytes.Buffer
	rend := uv.NewTerminalRenderer(&out, []string{"TERM=xterm-256color"})
	rend.SetFullscreen(true)
	rend.SetScrollOptim(true)
	rend.Resize(W, H)

	renderFrame := func() string {
		out.Reset()
		v := m.View()
		buf := uv.NewScreenBuffer(W, H)
		uv.NewStyledString(v.Content).Draw(&buf, buf.Bounds())
		rend.Render(buf.RenderBuffer)
		_ = rend.Flush()
		return out.String()
	}

	// Hardware scroll sequences (DECSTBM r, ScrollUp S, ScrollDown T, InsertLine L, DeleteLine M)
	reHardScroll := regexp.MustCompile(`\x1b\[[0-9;]*[STLM]|\x1b\[\d+;\d+r`)

	// Frame 0: initial full paint
	_ = renderFrame()

	// Test 1: Comms bar scrolling by 1, 2, 3 lines while tile map is visible
	for step := 1; step <= 4; step++ {
		m.Update(EngineMsg{Event: engine.UIEvent{
			Kind:    engine.UIEventComms,
			Session: "null",
			Raw:     fmt.Sprintf("[18:01] <Gossip: Rujur> 'new comms #%d'", step),
		}})
		diff := renderFrame()
		if match := reHardScroll.FindString(diff); match != "" {
			t.Fatalf("comms scroll step %d emitted hardware scroll sequence %q (would slice map overlay!)", step, match)
		}
	}

	// Test 2: Center MUD pane scrolling by 1, 3, and 9 lines (9 previously collided with i%9!)
	for _, n := range []int{1, 3, 9, 12} {
		for k := 0; k < n; k++ {
			sv.scroll.Append(fmt.Sprintf("Scroll batch +%d line %d: A swordsman is engulfed in your gas breath.", n, k))
		}
		diff := renderFrame()
		if match := reHardScroll.FindString(diff); match != "" {
			t.Fatalf("center scroll +%d emitted hardware scroll sequence %q (would slice map overlay!)", n, match)
		}
	}

	// Test 3: Same with left sidebar hidden (F2) so only right sidebar + Comms bar provide anti-scroll stamps!
	m.Update(tea.KeyPressMsg{Code: tea.KeyF2})
	_ = renderFrame()
	for _, n := range []int{1, 9} {
		for k := 0; k < n; k++ {
			sv.scroll.Append(fmt.Sprintf("No-left scroll +%d line %d: You extract some pristine bone.", n, k))
		}
		diff := renderFrame()
		if match := reHardScroll.FindString(diff); match != "" {
			t.Fatalf("no-left center scroll +%d emitted hardware scroll sequence %q", n, match)
		}
	}
}

func TestUpdateAvailableBadgeInTabBar(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.FilePath = filepath.Join(dir, "config.toml")
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 36})

	if strings.Contains(m.renderTabBar(), "#update") {
		t.Fatalf("did not expect update badge before updateCheckMsg")
	}

	m.Update(updateCheckMsg{info: &updater.ReleaseInfo{
		CurrentVersion: "1.2.0",
		LatestVersion:  "1.3.0",
		TagName:        "v1.3.0",
		HTMLURL:        "https://github.com/perlsaiyan/abacura/releases/tag/v1.3.0",
		Available:      true,
	}})

	bar := m.renderTabBar()
	if !strings.Contains(bar, "v1.3.0 (#update)") {
		t.Fatalf("expected update badge in tab bar, got %q", bar)
	}
}

func TestPaneAwareMouseSelectionClampsToPaneAndCopiesClipboard(t *testing.T) {
	var (
		mu     sync.Mutex
		copied string
	)
	origClip := writeOSClipboard
	writeOSClipboard = func(s string) error {
		mu.Lock()
		copied = s
		mu.Unlock()
		return nil
	}
	defer func() { writeOSClipboard = origClip }()

	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	sv := m.ensureView(m.activeSession)
	sv.scroll.Append("local buffs = {")
	sv.scroll.Append("  {name = \"Corpse Visage\"},")
	sv.scroll.Append("  {name = \"Unholy Aura\"},")
	sv.scroll.Append("}")

	rect, ok := m.textPaneByName("center")
	if !ok {
		t.Fatalf("expected center text pane rect")
	}

	// Drag from row 0 col 0 of center pane across into the right sidebar (X = m.width - 2)!
	// Selection MUST stay strictly clamped inside the center pane (zero sidebar bleed).
	m.Update(tea.MouseClickMsg(tea.Mouse{X: rect.x, Y: rect.y, Button: tea.MouseLeft}))
	if !m.selDragging || m.selPane != "center" {
		t.Fatalf("expected center pane drag started, got dragging=%v pane=%q", m.selDragging, m.selPane)
	}
	m.Update(tea.MouseMotionMsg(tea.Mouse{X: m.width - 2, Y: rect.y + 3, Button: tea.MouseLeft}))
	_, cmd := m.Update(tea.MouseReleaseMsg(tea.Mouse{X: m.width - 2, Y: rect.y + 3, Button: tea.MouseLeft}))
	if m.selDragging {
		t.Fatalf("expected selDragging cleared on mouse release")
	}
	if cmd == nil {
		t.Fatalf("expected clipboard copy tea.Cmd on release")
	}
	// Execute returned batch commands synchronously (skipping the 3s toast timer tick).
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				// Execute fast clipboard write & OSC 52 cmds (skip blocking timer by checking copied).
				go func(fn tea.Cmd) { _ = fn() }(c)
			}
		}
	}
	// Wait briefly for the goroutine clipboard hook.
	getCopied := func() string {
		mu.Lock()
		defer mu.Unlock()
		return copied
	}
	for i := 0; i < 50 && getCopied() == ""; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	want := "local buffs = {\n  {name = \"Corpse Visage\"},\n  {name = \"Unholy Aura\"},\n}"
	if got := sv.scroll.SelectedText(); got != want {
		t.Fatalf("SelectedText() = %q, want %q", got, want)
	}
	if gotCopied := getCopied(); gotCopied != want {
		t.Fatalf("OS clipboard copied = %q, want %q", gotCopied, want)
	}
	if !strings.Contains(m.copyToast, "Copied 4 lines") {
		t.Fatalf("expected copy toast in status bar, got %q", m.copyToast)
	}
	if !strings.Contains(m.renderStatusBar(), "Copied 4 lines") {
		t.Fatalf("expected status bar to render copy toast, got %q", m.renderStatusBar())
	}

	// Ctrl+C while a selection is active MUST copy & clear selection instead of returning tea.Quit!
	_, ctrlCCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if ctrlCCmd == nil {
		t.Fatalf("expected Ctrl+C with active selection to return copy cmd")
	}
	if sv.scroll.HasSelection() {
		t.Fatalf("expected Ctrl+C to clear selection after copying")
	}
	// Verify it did NOT emit tea.QuitMsg.
	if _, isQuit := ctrlCCmd().(tea.QuitMsg); isQuit {
		t.Fatalf("Ctrl+C with active selection must NOT quit Abacura!")
	}
}

func TestSplitScrollbackJumpToLiveKeysAndDividerClick(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Global.LogDir = ""
	cfg.Global.ScriptDirs = nil

	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	m := NewAppModel(mgr)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	sv := m.ensureView(m.activeSession)
	for i := 0; i < 80; i++ {
		sv.scroll.Append(fmt.Sprintf("combat log line %02d", i))
	}

	// 1. PgUp activates split-scrollback and shows status bar indicator.
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if sv.scroll.AtBottom() || !sv.scroll.IsSplitActive() {
		t.Fatalf("expected PgUp to activate split-scrollback")
	}
	if !strings.Contains(m.renderStatusBar(), "SCROLLBACK") {
		t.Fatalf("expected SCROLLBACK hint in status bar, got %q", m.renderStatusBar())
	}

	// 2. Esc jumps straight back to live bottom.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !sv.scroll.AtBottom() || sv.scroll.IsSplitActive() {
		t.Fatalf("expected Esc to jump back to live bottom")
	}

	// 3. Bare End jumps to bottom when input is empty.
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if !sv.scroll.AtBottom() {
		t.Fatalf("expected bare End (empty input) to jump back to live bottom")
	}

	// 4. Bare End preserves input editing when text is typed, while Ctrl+End still jumps to bottom.
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m.input.SetValue("cast heal")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if sv.scroll.AtBottom() {
		t.Fatalf("bare End with non-empty input should not steal cursor editing")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if !sv.scroll.AtBottom() {
		t.Fatalf("expected Ctrl+End to jump back to live bottom even with text in input")
	}
	m.input.Reset()

	// 5. Clicking the split-scrollback divider bar jumps back to live bottom!
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	rect, ok := m.textPaneByName("center")
	if !ok {
		t.Fatalf("expected center pane rect")
	}
	topH, _ := sv.scroll.SplitHeights()
	m.Update(tea.MouseClickMsg(tea.Mouse{X: rect.x + 5, Y: rect.y + topH, Button: tea.MouseLeft}))
	if !sv.scroll.AtBottom() || m.selDragging {
		t.Fatalf("expected clicking split-scrollback divider to jump to bottom without starting drag")
	}
}
