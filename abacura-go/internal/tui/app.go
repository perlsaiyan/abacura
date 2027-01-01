package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui/graphics"
	"github.com/perlsaiyan/abacura/abacura-go/internal/updater"
	"github.com/perlsaiyan/abacura/abacura-go/internal/version"
)

// updateCheckMsg delivers the async startup GitHub release check result to AppModel.
type updateCheckMsg struct {
	info *updater.ReleaseInfo
}

// copyToastClearMsg clears the transient clipboard copy confirmation in the status bar.
type copyToastClearMsg struct {
	seq uint64
}

// writeOSClipboard writes plain text to the local OS clipboard (swappable in tests).
var writeOSClipboard = clipboard.WriteAll

type textPaneRect struct {
	name string // "center", "split", "comms"
	sv   *ScrollView
	x, y int
	w, h int
}

// EngineMsg wraps an engine.UIEvent as a Bubble Tea message.
type EngineMsg struct {
	Event engine.UIEvent
}

// EngineBatchMsg coalesces a burst of engine.UIEvent updates into a single Bubble Tea
// Update/View cycle (preventing N full-screen renders for an N-line MUD combat round).
type EngineBatchMsg struct {
	Events []engine.UIEvent
}

// Styles defines the TUI theme using Lip Gloss v2.
type Styles struct {
	TabBar       lipgloss.Style
	TabActive    lipgloss.Style
	TabInactive  lipgloss.Style
	TabBadge     lipgloss.Style
	PaneBorder   lipgloss.Style
	PaneActive   lipgloss.Style
	Sidebar      lipgloss.Style
	SidebarDrag  lipgloss.Style
	SidebarTitle lipgloss.Style
	CommsBox     lipgloss.Style
	StatusBar    lipgloss.Style
	InputBox     lipgloss.Style
	ModalBox     lipgloss.Style
	ConfirmBar   lipgloss.Style
	Muted        lipgloss.Style
	Connected    lipgloss.Style
	Disconnected lipgloss.Style
	CombatBadge  lipgloss.Style
}

func DefaultStyles() Styles {
	t, _ := ResolveTheme("mocha")
	return StylesForTheme(t)
}

type tabHitBox struct {
	startX int
	endX   int
	name   string
}

type sessionView struct {
	scroll       *ScrollView
	commsScroll  *ScrollView
	comms        []string
	unreadComms  int
	aiEntries    []ai.CopilotEntry
	aiStreaming  string
	vitals       mud.GenericVitals
	queue        automation.TaskSnapshot
	mapStyle     atlas.MapStyle
	connected    bool
	passwordMode bool
	history      []string
	histIdx      int

	cachedMapVnum    string
	cachedMapStyle   atlas.MapStyle
	cachedMapW       int
	cachedMapH       int
	cachedMapVersion uint64
	cachedMapZoom    int
	cachedMapStr     string
	cachedMapImg     *image.RGBA
	cachedMapKey     string

	leftGen        uint64
	rightGen       uint64
	leftPaneKey    string
	leftPaneCache  string
	rightPaneKey   string
	rightPaneCache string
}

type persistedLayout struct {
	LeftWidth   int            `json:"left_width"`
	RightWidth  int            `json:"right_width"`
	AIWidth     int            `json:"ai_width"`
	MapHeight   int            `json:"map_height"`
	CommsHeight int            `json:"comms_height,omitempty"`
	TileZoom    int            `json:"tile_zoom"`
	ShowLeft    bool           `json:"show_left"`
	ShowRight   bool           `json:"show_right"`
	ShowComms   bool           `json:"show_comms"`
	ShowAI      bool           `json:"show_ai"`
	MapStyle    atlas.MapStyle `json:"map_style"`
}

// AppModel is the root Bubble Tea v2 model for Abacura.
type AppModel struct {
	backend Backend
	theme   Theme
	styles  Styles

	width  int
	height int

	activeSession    string
	secondarySession string
	splitMode        bool

	showLeftSidebar  bool
	showRightSidebar bool
	showComms        bool
	showAIDrawer     bool
	showBigMap       bool
	settingsModal    *SettingsModal

	// Draggable sidebar widths & map/comms heights (persisted to SQLite kv_state).
	leftWidth       int
	rightWidth      int
	aiWidth         int
	mapHeight       int
	commsHeightPref int
	tileZoom        int
	defaultMapStyle atlas.MapStyle
	dragTarget      string // "", "left", "right", "ai", "map", "comms"

	pendingAI []ai.PendingAction

	// Optional terminal graphics preview (Kitty/Sixel native tea.Image or TrueColor half-block).
	gfxProtocol  graphics.Protocol
	previewImage image.Image
	previewPath  string

	// Cached F8 big-map renders + click selection so View() never re-renders on blink ticks.
	bigMapKey        string
	bigMapImg        *image.RGBA
	bigMapTextKey    string
	bigMapText       string
	bigMapSelectVnum string
	bigMapStatus     string

	// Interactive Tab autocomplete + clickable tab bar + direct AI input mode.
	tabMatches []string
	tabIdx     int
	tabBoxes    []tabHitBox
	aiInput     bool
	searchMode  bool
	searchInput textinput.Model

	// Pane-aware mouse text selection & clipboard copy state.
	selPane        string // "", "center", "split", "comms"
	selDragging    bool
	lastClickAt    time.Time
	lastClickX     int
	lastClickY     int
	clickCount     int
	copyToast      string
	copyToastSeq   uint64

	views      map[string]*sessionView
	input      textinput.Model

	// Non-nil when a newer GitHub Release was detected on startup.
	updateAvailable *updater.ReleaseInfo
}

// NewAppModel constructs the root TUI model bound to an in-process engine Manager.
func NewAppModel(mgr *engine.Manager) *AppModel {
	return NewAppModelWithBackend(NewLocalBackend(mgr))
}

// NewAppModelWithBackend constructs the root TUI model bound to any tui.Backend
// (standalone LocalBackend or remote daemon.Client over Unix socket).
func NewAppModelWithBackend(backend Backend) *AppModel {
	ti := textinput.New()
	ti.Prompt = "❯ "
	if backend.IsRemote() {
		ti.Placeholder = "Type command or #help (F9 Setup | F5 AI | F8 Map | Ctrl+Q Detach)"
	} else {
		ti.Placeholder = "Type command or #help (F9 Setup | F5 AI | F6 Split | F8 Map | Ctrl+X AI Kill | Ctrl+C Quit)"
	}
	ti.Focus()

	si := textinput.New()
	si.Prompt = "Search ❯ "
	si.Placeholder = "substring or /regex/ (Enter/Up:Prev  Down:Next  Esc:Close)"

	cfg := backend.Config()
	initThemeName := "mocha"
	gfxPref := ""
	if cfg != nil {
		initThemeName = cfg.Global.Theme
		gfxPref = cfg.Global.GraphicsProtocol
	}
	initTheme, _ := ResolveTheme(initThemeName)
	active := backend.ActiveSession()
	if active == "" {
		active = "null"
	}
	m := &AppModel{
		backend:          backend,
		theme:            initTheme,
		styles:           StylesForTheme(initTheme),
		width:            120,
		height:           40,
		activeSession:    active,
		showLeftSidebar:  true,
		showRightSidebar: true,
		leftWidth:        28,
		rightWidth:       30,
		aiWidth:          34,
		mapHeight:        12,
		commsHeightPref:  7,
		tileZoom:         24,
		defaultMapStyle:  atlas.MapStyleAuto,
		gfxProtocol:      graphics.DetectProtocol(gfxPref),
		views:            make(map[string]*sessionView),
		input:            ti,
		searchInput:      si,
	}

	m.loadLayout()

	for _, name := range backend.SessionNames() {
		m.ensureView(name)
	}
	m.syncPasswordMode()
	m.relayout()
	return m
}

func (m *AppModel) loadLayout() {
	raw := m.backend.LoadLayout()
	if raw == "" {
		return
	}
	var pl persistedLayout
	if json.Unmarshal([]byte(raw), &pl) != nil {
		return
	}
	if pl.LeftWidth >= 14 && pl.LeftWidth <= 60 {
		m.leftWidth = pl.LeftWidth
	}
	if pl.RightWidth >= 14 && pl.RightWidth <= 60 {
		m.rightWidth = pl.RightWidth
	}
	if pl.AIWidth >= 16 && pl.AIWidth <= 60 {
		m.aiWidth = pl.AIWidth
	}
	if pl.MapHeight >= 3 && pl.MapHeight <= 60 {
		m.mapHeight = pl.MapHeight
	}
	if pl.CommsHeight >= 5 && pl.CommsHeight <= 30 {
		m.commsHeightPref = pl.CommsHeight
	}
	if pl.TileZoom >= 12 && pl.TileZoom <= 64 {
		m.tileZoom = pl.TileZoom
	}
	m.showLeftSidebar = pl.ShowLeft
	m.showRightSidebar = pl.ShowRight
	m.showComms = pl.ShowComms
	m.showAIDrawer = pl.ShowAI
	if pl.MapStyle != "" {
		m.defaultMapStyle = pl.MapStyle
	}
}

func (m *AppModel) saveLayout() {
	b, err := json.Marshal(persistedLayout{
		LeftWidth:   m.leftWidth,
		RightWidth:  m.rightWidth,
		AIWidth:     m.aiWidth,
		MapHeight:   m.mapHeight,
		CommsHeight: m.commsHeightPref,
		TileZoom:    m.tileZoom,
		ShowLeft:    m.showLeftSidebar,
		ShowRight:   m.showRightSidebar,
		ShowComms:   m.showComms,
		ShowAI:      m.showAIDrawer,
		MapStyle:    m.defaultMapStyle,
	})
	if err == nil {
		m.backend.SaveLayout(string(b))
	}
}

func (m *AppModel) ensureView(name string) *sessionView {
	if sv, ok := m.views[name]; ok {
		return sv
	}
	maxLines := 10000
	if cfg := m.backend.Config(); cfg != nil && cfg.Global.ScrollbackLines > 0 {
		maxLines = cfg.Global.ScrollbackLines
	}
	sv := &sessionView{
		scroll:      NewScrollView(maxLines),
		commsScroll: NewScrollView(1000),
		mapStyle:    m.defaultMapStyle,
		histIdx:     -1,
	}
	sv.scroll.SetSplitScrollback(true)
	if snap, ok := m.backend.SessionSnapshot(name); ok {
		sv.connected = snap.Connected
		sv.passwordMode = snap.PasswordOn
		sv.vitals = snap.Vitals
		sv.queue = snap.Queue
		if snap.MapStyle != "" && snap.MapStyle != atlas.MapStyleAuto {
			sv.mapStyle = snap.MapStyle
		}
		for _, l := range snap.Scrollback {
			sv.scroll.Append(l.Raw)
		}
		for _, c := range snap.Comms {
			sv.comms = append(sv.comms, c.Raw)
			sv.commsScroll.Append(fixDarkBlackANSI(c.Raw))
		}
		sv.aiEntries = snap.AIEntries
	}
	m.views[name] = sv
	return sv
}

func (m *AppModel) Init() tea.Cmd {
	cfg := m.backend.Config()
	if (cfg == nil || cfg.Global.CheckUpdatesEnabled()) && !updater.UpdateCheckDisabled() {
		return tea.Batch(textinput.Blink, checkUpdateCmd())
	}
	return textinput.Blink
}

func checkUpdateCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		info, err := updater.DefaultClient().Check(ctx, version.Version)
		if err != nil || info == nil || !info.Available {
			return updateCheckMsg{}
		}
		return updateCheckMsg{info: info}
	}
}

func (m *AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.backend.Resize(uint16(max(20, msg.Width)), uint16(max(10, msg.Height)))
		m.relayout()
		return m, nil

	case updateCheckMsg:
		if msg.info != nil && msg.info.Available {
			m.updateAvailable = msg.info
			sv := m.ensureView(m.activeSession)
			if !sv.vitals.InCombat {
				sv.scroll.Append(fmt.Sprintf("# [update] Abacura %s is available (you have v%s) — run `#update install` to upgrade, or visit %s",
					msg.info.TagName, msg.info.CurrentVersion, msg.info.HTMLURL))
			}
		}
		return m, nil

	case copyToastClearMsg:
		if msg.seq == m.copyToastSeq {
			m.copyToast = ""
		}
		return m, nil

	case EngineMsg:
		return m.handleEngineEvent(msg.Event)

	case EngineBatchMsg:
		var cmds []tea.Cmd
		for _, ev := range msg.Events {
			_, cmd := m.handleEngineEvent(ev)
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			if ev.Kind == engine.UIEventQuit {
				return m, tea.Quit
			}
		}
		if len(cmds) == 0 {
			return m, nil
		}
		if len(cmds) == 1 {
			return m, cmds[0]
		}
		return m, tea.Batch(cmds...)

	case tea.KeyPressMsg:
		if m.settingsModal != nil {
			closed, connectName, cmd := m.settingsModal.Update(msg)
			if cfg := m.backend.Config(); cfg != nil {
				m.applyTheme(cfg.Global.Theme, false)
			}
			if closed {
				m.settingsModal = nil
				if cfg := m.backend.Config(); cfg != nil {
					m.gfxProtocol = graphics.DetectProtocol(cfg.Global.GraphicsProtocol)
				}
				m.relayout()
			}
			if connectName != "" {
				return m, func() tea.Msg {
					_ = m.backend.Connect(connectName, "", 0, false)
					return nil
				}
			}
			return m, cmd
		}
		return m.handleKey(msg)

	case tea.MouseClickMsg:
		if m.settingsModal != nil {
			closed, connectName, cmd := m.settingsModal.Update(msg)
			if closed {
				m.settingsModal = nil
				m.relayout()
			}
			if connectName != "" {
				return m, func() tea.Msg {
					_ = m.backend.Connect(connectName, "", 0, false)
					return nil
				}
			}
			return m, cmd
		}
		return m.handleMouseClick(msg)

	case tea.MouseMotionMsg:
		return m.handleMouseMotion(msg)

	case tea.MouseReleaseMsg:
		if m.dragTarget != "" {
			m.dragTarget = ""
			m.saveLayout()
			return m, nil
		}
		if m.selDragging {
			m.selDragging = false
			if r, ok := m.textPaneByName(m.selPane); ok && r.sv != nil {
				if r.sv.HasSelection() {
					return m, m.copySelectedText(r.sv.SelectedText())
				}
				r.sv.ClearSelection()
			}
			m.selPane = ""
		}
		return m, nil

	case tea.MouseWheelMsg:
		mouse := msg.Mouse()
		if m.showBigMap {
			if mouse.Button == tea.MouseWheelUp {
				m.tileZoom = clampInt(m.tileZoom+6, 12, 64)
				m.ensureView(m.activeSession).cachedMapVnum = ""
			} else if mouse.Button == tea.MouseWheelDown {
				m.tileZoom = clampInt(m.tileZoom-6, 12, 64)
				m.ensureView(m.activeSession).cachedMapVnum = ""
			}
			return m, nil
		}
		if sv := m.views[m.activeSession]; sv != nil {
			commsH := m.commsHeight()
			if commsH > 0 && mouse.Y >= 1 && mouse.Y < 1+commsH {
				if mouse.Button == tea.MouseWheelUp {
					sv.commsScroll.ScrollUp(2)
				} else if mouse.Button == tea.MouseWheelDown {
					sv.commsScroll.ScrollDown(2)
				}
				return m, nil
			}
			if mouse.Button == tea.MouseWheelUp {
				sv.scroll.ScrollUp(3)
			} else if mouse.Button == tea.MouseWheelDown {
				sv.scroll.ScrollDown(3)
			}
		}
		return m, nil
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *AppModel) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	mouse := msg.Mouse()

	// 1. Clickable top session tab bar (row 0).
	if mouse.Y == 0 && mouse.Button == tea.MouseLeft && !m.showBigMap {
		for _, tb := range m.tabBoxes {
			if mouse.X >= tb.startX && mouse.X < tb.endX {
				target := tb.name
				m.activeSession = target
				m.syncPasswordMode()
				m.relayout()
				return m, func() tea.Msg {
					m.backend.SetActive(target)
					return nil
				}
			}
		}
		return m, nil
	}

	// 2. Click-to-travel inside F8 full-screen big map modal!
	if m.showBigMap && (mouse.Button == tea.MouseLeft || mouse.Button == tea.MouseRight) {
		mapW := max(10, m.width-4)
		mapH := max(5, m.height-5) // border(2) + header(1) + footer(1) + padding
		relCol := mouse.X - 2
		relRow := mouse.Y - 2
		if relCol >= 0 && relCol < mapW && relRow >= 0 && relRow < mapH {
			return m.handleMapRoomClick(mapW, mapH, relCol, relRow, mouse.Button == tea.MouseRight || mouse.Mod.Contains(tea.ModAlt), true)
		}
		return m, nil
	}

	leftW, rightW, aiW := m.sidebarWidths()
	centerW := max(20, m.width-leftW-rightW-aiW)

	// 3. Click inside AI drawer toggles direct AI chat input mode.
	if aiW > 0 && mouse.Button == tea.MouseLeft {
		aiStart := leftW + centerW + rightW
		if mouse.X > aiStart+1 && mouse.X < m.width {
			m.setAIInputMode(true)
			return m, nil
		}
	}

	// 4. Right-click or left-click on sidebar minimap rooms (click-to-travel!).
	if rightW > 0 && (mouse.Button == tea.MouseLeft || mouse.Button == tea.MouseRight) {
		rightEdge := leftW + centerW
		commsH := m.commsHeight()
		bodyH := max(5, m.height-1-commsH-m.confirmHeight()-1-2)
		mapH := m.effectiveMapHeight(bodyH)
		mapX := rightEdge + 2
		mapY := 1 + commsH + 2
		innerW := max(10, rightW-4)
		if mouse.X >= mapX && mouse.X < mapX+innerW && mouse.Y >= mapY && mouse.Y < mapY+mapH {
			return m.handleMapRoomClick(innerW, mapH, mouse.X-mapX, mouse.Y-mapY, mouse.Button == tea.MouseRight || mouse.Mod.Contains(tea.ModAlt), false)
		}
	}

	if mouse.Button != tea.MouseLeft {
		return m, nil
	}

	// 5. Hit-test Comms bottom border, vertical sidebar borders & horizontal map resize handle.
	if commsH := m.commsHeight(); commsH > 0 && (mouse.Y == commsH || mouse.Y == commsH+1) {
		m.clearAllSelections()
		m.dragTarget = "comms"
		return m, nil
	}
	if leftW > 0 && absInt(mouse.X-(leftW-1)) <= 1 {
		m.clearAllSelections()
		m.dragTarget = "left"
		return m, nil
	}
	if rightW > 0 {
		rightEdge := leftW + centerW
		if absInt(mouse.X-rightEdge) <= 1 {
			m.clearAllSelections()
			m.dragTarget = "right"
			return m, nil
		}
		if mouse.X > rightEdge && mouse.X < rightEdge+rightW-1 {
			commsH := m.commsHeight()
			bodyH := max(5, m.height-1-commsH-m.confirmHeight()-m.searchHeight()-1-2)
			mapH := m.effectiveMapHeight(bodyH)
			dividerY := 1 + commsH + 2 + mapH
			if absInt(mouse.Y-dividerY) <= 1 {
				m.clearAllSelections()
				m.dragTarget = "map"
				return m, nil
			}
		}
	}
	if aiW > 0 {
		aiEdge := leftW + centerW + rightW
		if absInt(mouse.X-aiEdge) <= 1 {
			m.clearAllSelections()
			m.dragTarget = "ai"
			return m, nil
		}
	}

	// 6. Pane-aware text selection inside center output, split pane, or Comms bar!
	// Left-click & drag highlights strictly within that pane (never bleeding into sidebars)
	// and auto-copies to the system clipboard (OS clipboard + OSC 52) on release.
	if r, ok := m.textPaneAt(mouse.X, mouse.Y); ok && r.sv != nil {
		if m.aiInput {
			m.setAIInputMode(false)
		}
		relX := mouse.X - r.x
		relY := mouse.Y - r.y

		// Clicking the split-scrollback divider bar jumps immediately back to live output!
		if r.sv.IsDividerRow(relY) {
			r.sv.GotoBottom()
			r.sv.ClearSelection()
			m.selDragging = false
			m.selPane = ""
			return m, nil
		}

		m.clearSelectionsExcept(r.name)

		now := time.Now()
		if !m.lastClickAt.IsZero() && now.Sub(m.lastClickAt) <= 400*time.Millisecond &&
			absInt(mouse.X-m.lastClickX) <= 1 && absInt(mouse.Y-m.lastClickY) <= 1 {
			m.clickCount++
		} else {
			m.clickCount = 1
		}
		m.lastClickAt = now
		m.lastClickX = mouse.X
		m.lastClickY = mouse.Y

		if m.clickCount == 2 {
			m.selDragging = false
			m.selPane = r.name
			if r.sv.SelectWordAt(relX, relY) {
				return m, m.copySelectedText(r.sv.SelectedText())
			}
			return m, nil
		}
		if m.clickCount >= 3 {
			m.clickCount = 0
			m.selDragging = false
			m.selPane = r.name
			if r.sv.SelectLineAt(relY) {
				return m, m.copySelectedText(r.sv.SelectedText())
			}
			return m, nil
		}

		if r.sv.StartSelection(relX, relY) {
			m.selPane = r.name
			m.selDragging = true
		} else {
			m.selPane = ""
			m.selDragging = false
		}
		return m, nil
	}

	m.clearAllSelections()
	return m, nil
}

func (m *AppModel) textPaneRects() []textPaneRect {
	if m.width <= 0 || m.height <= 0 || m.showBigMap || m.settingsModal != nil {
		return nil
	}
	leftW, rightW, aiW := m.sidebarWidths()
	centerW := max(20, m.width-leftW-rightW-aiW)
	commsH := m.commsHeight()
	confirmH := m.confirmHeight()
	searchH := m.searchHeight()
	bodyH := max(5, m.height-1-commsH-confirmH-searchH-1-2)
	bodyY := 1 + commsH

	var out []textPaneRect
	activeSV := m.ensureView(m.activeSession)

	if commsH > 0 && activeSV != nil {
		out = append(out, textPaneRect{
			name: "comms",
			sv:   activeSV.commsScroll,
			x:    2,
			y:    3,
			w:    max(10, m.width-4),
			h:    max(1, commsH-3),
		})
	}

	if m.splitMode && m.secondarySession != "" && m.secondarySession != m.activeSession {
		w1 := centerW / 2
		w2 := centerW - w1
		sv1 := m.ensureView(m.activeSession)
		sv2 := m.ensureView(m.secondarySession)
		out = append(out,
			textPaneRect{
				name: "center",
				sv:   sv1.scroll,
				x:    leftW + 1,
				y:    bodyY + 2,
				w:    max(10, w1-2),
				h:    max(1, bodyH-3),
			},
			textPaneRect{
				name: "split",
				sv:   sv2.scroll,
				x:    leftW + w1 + 1,
				y:    bodyY + 2,
				w:    max(10, w2-2),
				h:    max(1, bodyH-3),
			},
		)
	} else if activeSV != nil {
		out = append(out, textPaneRect{
			name: "center",
			sv:   activeSV.scroll,
			x:    leftW + 1,
			y:    bodyY + 1,
			w:    max(10, centerW-2),
			h:    max(1, bodyH-2),
		})
	}
	return out
}

func (m *AppModel) textPaneAt(x, y int) (textPaneRect, bool) {
	for _, r := range m.textPaneRects() {
		if x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h {
			return r, true
		}
	}
	return textPaneRect{}, false
}

func (m *AppModel) textPaneByName(name string) (textPaneRect, bool) {
	if name == "" {
		return textPaneRect{}, false
	}
	for _, r := range m.textPaneRects() {
		if r.name == name {
			return r, true
		}
	}
	return textPaneRect{}, false
}

func (m *AppModel) clearAllSelections() {
	m.selDragging = false
	m.selPane = ""
	for _, sv := range m.views {
		if sv != nil {
			sv.scroll.ClearSelection()
			sv.commsScroll.ClearSelection()
		}
	}
}

func (m *AppModel) clearSelectionsExcept(keepPane string) {
	keepRect, hasKeep := m.textPaneByName(keepPane)
	for _, sv := range m.views {
		if sv == nil {
			continue
		}
		if !hasKeep || sv.scroll != keepRect.sv {
			sv.scroll.ClearSelection()
		}
		if !hasKeep || sv.commsScroll != keepRect.sv {
			sv.commsScroll.ClearSelection()
		}
	}
}

func (m *AppModel) activeSelectedText() string {
	if r, ok := m.textPaneByName(m.selPane); ok && r.sv != nil && r.sv.HasSelection() {
		return r.sv.SelectedText()
	}
	for _, r := range m.textPaneRects() {
		if r.sv != nil && r.sv.HasSelection() {
			return r.sv.SelectedText()
		}
	}
	return ""
}

func (m *AppModel) copySelectedText(text string) tea.Cmd {
	if text == "" {
		return nil
	}
	lineCount := strings.Count(text, "\n") + 1
	charCount := len([]rune(text))
	if lineCount == 1 {
		m.copyToast = fmt.Sprintf("✓ Copied %d chars", charCount)
	} else {
		m.copyToast = fmt.Sprintf("✓ Copied %d lines (%d chars)", lineCount, charCount)
	}
	m.copyToastSeq++
	seq := m.copyToastSeq

	return tea.Batch(
		tea.SetClipboard(text),
		func() tea.Msg {
			_ = writeOSClipboard(text)
			return nil
		},
		tea.Tick(3*time.Second, func(time.Time) tea.Msg {
			return copyToastClearMsg{seq: seq}
		}),
	)
}

func (m *AppModel) handleMapRoomClick(mapW, mapH, relCol, relRow int, autoGo, fromBigMap bool) (tea.Model, tea.Cmd) {
	sv := m.ensureView(m.activeSession)
	if sv.vitals.RoomVnum == "" {
		return m, nil
	}
	room, found := m.backend.RoomAtCell(m.activeSession, sv.vitals.RoomVnum, mapW, mapH, relCol, relRow, sv.mapStyle, m.tileZoom, sv.vitals.Wilderness)
	if !found || room.Vnum == "" {
		if fromBigMap {
			m.bigMapSelectVnum = ""
			m.bigMapStatus = "No room at clicked cell — click a room tile (LClick: inspect/path, RClick: walk there)"
		}
		return m, nil
	}
	if fromBigMap {
		m.bigMapSelectVnum = room.Vnum
		if room.Vnum == sv.vitals.RoomVnum {
			m.bigMapStatus = fmt.Sprintf("Current room: [%s] %s (%s)", room.Vnum, room.Name, room.AreaName)
		} else if p, ok := m.backend.FindPath(m.activeSession, sv.vitals.RoomVnum, room.Vnum, sv.vitals.Level); ok {
			m.bigMapStatus = fmt.Sprintf("Selected [%s] %s — %d steps: %s  (Enter or Right-Click to walk)",
				room.Vnum, room.Name, len(p.Steps), p.Simplified())
		} else {
			m.bigMapStatus = fmt.Sprintf("Selected [%s] %s — no known path from %s", room.Vnum, room.Name, sv.vitals.RoomVnum)
		}
	}
	cmdStr := "#travel " + room.Vnum
	if autoGo {
		cmdStr = "#goto " + room.Vnum
		if fromBigMap {
			m.showBigMap = false
		}
	}
	target := m.activeSession
	return m, func() tea.Msg {
		m.backend.HandleInput(target, cmdStr)
		return nil
	}
}

func (m *AppModel) setAIInputMode(on bool) {
	m.aiInput = on
	if on {
		if !m.showAIDrawer {
			m.showAIDrawer = true
			m.relayout()
		}
		m.input.Prompt = "AI ❯ "
	} else {
		m.input.Prompt = "❯ "
	}
}

func (m *AppModel) handleMouseMotion(msg tea.MouseMotionMsg) (tea.Model, tea.Cmd) {
	mouse := msg.Mouse()
	if m.selDragging {
		if r, ok := m.textPaneByName(m.selPane); ok && r.sv != nil {
			if mouse.Y < r.y {
				r.sv.ScrollUp(1)
			} else if mouse.Y >= r.y+r.h {
				r.sv.ScrollDown(1)
			}
			relX := clampInt(mouse.X-r.x, 0, r.w)
			relY := clampInt(mouse.Y-r.y, 0, max(0, r.h-1))
			r.sv.UpdateSelection(relX, relY)
		}
		return m, nil
	}
	if m.dragTarget == "" {
		return m, nil
	}
	const minSidebar = 14
	const maxSidebar = 60

	switch m.dragTarget {
	case "left":
		m.leftWidth = clampInt(mouse.X+1, minSidebar, min(maxSidebar, m.width-40))
	case "right":
		aiW := 0
		if m.showAIDrawer {
			aiW = m.aiWidth
		}
		newRight := m.width - aiW - mouse.X
		m.rightWidth = clampInt(newRight, minSidebar, min(maxSidebar, m.width-40))
	case "ai":
		newAI := m.width - mouse.X
		m.aiWidth = clampInt(newAI, minSidebar, min(maxSidebar, m.width-40))
	case "comms":
		maxComms := max(5, m.height/3)
		m.commsHeightPref = clampInt(mouse.Y, 5, maxComms)
	case "map":
		commsH := m.commsHeight()
		bodyH := max(5, m.height-1-commsH-m.confirmHeight()-1-2)
		sidebarTop := 1 + commsH
		desired := mouse.Y - (sidebarTop + 2)
		m.mapHeight = clampInt(desired, 3, max(6, bodyH-8))
	}
	m.relayout()
	return m, nil
}

func (m *AppModel) handleEngineEvent(ev engine.UIEvent) (tea.Model, tea.Cmd) {
	switch ev.Kind {
	case engine.UIEventQuit:
		return m, tea.Quit

	case engine.UIEventSessionCreated:
		m.ensureView(ev.Session)
		if m.secondarySession == "" && ev.Session != m.activeSession {
			m.secondarySession = ev.Session
		}
		m.relayout()

	case engine.UIEventSessionSwitch:
		m.ensureView(ev.Session)
		m.activeSession = ev.Session
		m.syncPasswordMode()
		m.relayout()

	case engine.UIEventLine:
		sv := m.ensureView(ev.Session)
		sv.scroll.Append(ev.Raw)

	case engine.UIEventComms:
		sv := m.ensureView(ev.Session)
		sv.comms = append(sv.comms, ev.Raw)
		if len(sv.comms) > 1000 {
			sv.comms = sv.comms[len(sv.comms)-1000:]
		}
		sv.commsScroll.Append(fixDarkBlackANSI(ev.Raw))
		if !ev.CommsSilent && (!m.showComms || ev.Session != m.activeSession) {
			sv.unreadComms++
		}

	case engine.UIEventStateChange:
		sv := m.ensureView(ev.Session)
		sv.connected = ev.Connected
		sv.vitals = ev.Vitals
		sv.leftGen++
		sv.rightGen++

	case engine.UIEventPanelsUpdated:
		sv := m.ensureView(ev.Session)
		sv.leftGen++
		sv.rightGen++

	case engine.UIEventQueueUpdate:
		sv := m.ensureView(ev.Session)
		sv.queue = ev.Queue
		sv.rightGen++

	case engine.UIEventMapStyle:
		sv := m.ensureView(ev.Session)
		sv.mapStyle = ev.MapStyle
		sv.cachedMapVnum = ""
		sv.rightGen++
		m.defaultMapStyle = ev.MapStyle
		m.saveLayout()

	case engine.UIEventTileZoom:
		if ev.TileZoom >= 12 && ev.TileZoom <= 64 {
			m.tileZoom = ev.TileZoom
			for _, sv := range m.views {
				sv.cachedMapVnum = ""
				sv.rightGen++
			}
			m.saveLayout()
		}

	case engine.UIEventAIDrawer:
		sv := m.ensureView(ev.Session)
		sv.aiEntries = ev.DrawerEntries
		sv.aiStreaming = ""
		if !m.showAIDrawer && len(ev.DrawerEntries) > 0 {
			m.showAIDrawer = true
			m.relayout()
		}

	case engine.UIEventAIStreamDelta:
		sv := m.ensureView(ev.Session)
		if ev.StreamDone {
			sv.aiStreaming = ""
		} else {
			sv.aiStreaming += ev.StreamDelta
			if !m.showAIDrawer {
				m.showAIDrawer = true
				m.relayout()
			}
		}

	case engine.UIEventAIPending:
		m.pendingAI = ev.PendingAI
		m.relayout()

	case engine.UIEventImage:
		if ev.ImagePath == "" {
			m.previewImage = nil
			m.previewPath = ""
		} else if img, err := graphics.LoadImage(ev.ImagePath); err == nil {
			m.previewImage = img
			m.previewPath = ev.ImagePath
		}

	case engine.UIEventOpenSetup:
		m.settingsModal = NewSettingsModalWithBackend(m.backend, m.styles)
		return m, nil

	case engine.UIEventThemeChange:
		targetSes := ev.Session
		if targetSes == "" {
			targetSes = m.activeSession
		}
		if strings.TrimSpace(ev.ThemeName) == "" {
			m.backend.OutputClient(targetSes, FormatThemeList(m.theme.Name))
			return m, nil
		}
		t, matched := ResolveTheme(ev.ThemeName)
		if !matched {
			m.backend.OutputClient(targetSes, fmt.Sprintf("# Unknown theme %q.\n%s", ev.ThemeName, FormatThemeList(m.theme.Name)))
			return m, nil
		}
		m.applyTheme(t.Name, true)
		m.backend.OutputClient(targetSes, fmt.Sprintf("# Theme switched to %s (%s) and saved to config.toml.", t.Name, t.Label))
		return m, nil

	case engine.UIEventPasswordMode:
		sv := m.ensureView(ev.Session)
		sv.passwordMode = ev.PasswordOn
		if ev.Session == m.activeSession {
			m.syncPasswordMode()
		}
	}
	return m, nil
}

func (m *AppModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.showBigMap {
		switch key {
		case "esc", "f8", "q":
			m.showBigMap = false
			m.saveLayout()
			return m, nil
		case "enter":
			if m.bigMapSelectVnum != "" {
				dest := m.bigMapSelectVnum
				target := m.activeSession
				m.showBigMap = false
				m.saveLayout()
				return m, func() tea.Msg {
					m.backend.HandleInput(target, "#goto "+dest)
					return nil
				}
			}
			return m, nil
		case "t":
			sv := m.ensureView(m.activeSession)
			if sv.mapStyle == atlas.MapStyleTiles {
				sv.mapStyle = atlas.MapStyleAuto
			} else {
				sv.mapStyle = atlas.MapStyleTiles
			}
			sv.cachedMapVnum = ""
			m.defaultMapStyle = sv.mapStyle
			return m, nil
		case "+", "=":
			m.tileZoom = clampInt(m.tileZoom+6, 12, 64)
			m.ensureView(m.activeSession).cachedMapVnum = ""
			return m, nil
		case "-", "_":
			m.tileZoom = clampInt(m.tileZoom-6, 12, 64)
			m.ensureView(m.activeSession).cachedMapVnum = ""
			return m, nil
		}
	}
	if m.previewImage != nil && key == "esc" {
		m.previewImage = nil
		m.previewPath = ""
		return m, nil
	}
	if m.aiInput && key == "esc" {
		m.setAIInputMode(false)
		return m, nil
	}
	if key == "esc" && m.activeSelectedText() != "" {
		m.clearAllSelections()
		return m, nil
	}

	// Interactive Ctrl+F scrollback search mode!
	if m.searchMode {
		sv := m.ensureView(m.activeSession)
		switch key {
		case "esc", "ctrl+f":
			m.searchMode = false
			m.searchInput.Blur()
			m.input.Focus()
			sv.scroll.ClearSearch()
			m.relayout()
			return m, nil
		case "enter", "up", "ctrl+p":
			sv.scroll.PrevMatch()
			return m, nil
		case "down", "ctrl+n", "shift+tab":
			sv.scroll.NextMatch()
			return m, nil
		}
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		sv.scroll.SetSearch(m.searchInput.Value())
		return m, cmd
	}

	// Esc when scrolled up jumps straight back to live bottom (collapsing split-scrollback)!
	if key == "esc" {
		if sv := m.views[m.activeSession]; sv != nil {
			if !sv.scroll.AtBottom() {
				sv.scroll.GotoBottom()
				return m, nil
			}
			if !sv.commsScroll.AtBottom() {
				sv.commsScroll.GotoBottom()
				return m, nil
			}
		}
	}

	// Reset Tab completion cycle on any non-Tab keypress.
	if key != "tab" {
		m.tabMatches = nil
		m.tabIdx = 0
	}

	switch key {
	case "ctrl+f":
		m.searchMode = true
		m.input.Blur()
		m.searchInput.Focus()
		sv := m.ensureView(m.activeSession)
		if q := sv.scroll.SearchQuery(); q != "" {
			m.searchInput.SetValue(q)
			m.searchInput.CursorEnd()
		}
		sv.scroll.SetSearch(m.searchInput.Value())
		m.relayout()
		return m, nil
	case "tab":
		if len(m.tabMatches) == 0 {
			m.tabMatches = m.backend.CompleteInput(m.activeSession, m.input.Value())
			m.tabIdx = 0
		}
		if len(m.tabMatches) > 0 {
			m.input.SetValue(m.tabMatches[m.tabIdx])
			m.input.CursorEnd()
			m.tabIdx = (m.tabIdx + 1) % len(m.tabMatches)
		}
		return m, nil

	case "alt+a":
		m.setAIInputMode(!m.aiInput)
		return m, nil

	case "ctrl+q":
		return m, tea.Quit

	case "ctrl+c":
		if sel := m.activeSelectedText(); sel != "" {
			cmd := m.copySelectedText(sel)
			m.clearAllSelections()
			return m, cmd
		}
		if m.input.Value() != "" {
			m.input.Reset()
			return m, nil
		}
		return m, tea.Quit

	// Global instant AI panic kill-switch!
	case "ctrl+x":
		return m, func() tea.Msg {
			m.backend.KillAI()
			return nil
		}

	case "alt+y":
		if len(m.pendingAI) > 0 {
			return m, func() tea.Msg {
				_ = m.backend.ApproveAI("")
				return nil
			}
		}
		return m, nil

	case "alt+n":
		if len(m.pendingAI) > 0 {
			return m, func() tea.Msg {
				m.backend.DenyAI("")
				return nil
			}
		}
		return m, nil

	case "f2":
		m.showLeftSidebar = !m.showLeftSidebar
		m.relayout()
		m.saveLayout()
		return m, nil

	case "f3":
		m.showRightSidebar = !m.showRightSidebar
		m.relayout()
		m.saveLayout()
		return m, nil

	case "f4":
		m.showComms = !m.showComms
		if m.showComms {
			m.ensureView(m.activeSession).unreadComms = 0
		}
		m.relayout()
		m.saveLayout()
		return m, nil

	case "f5":
		m.showAIDrawer = !m.showAIDrawer
		m.relayout()
		m.saveLayout()
		return m, nil

	case "f6":
		m.splitMode = !m.splitMode
		if m.splitMode && (m.secondarySession == "" || m.secondarySession == m.activeSession) {
			m.pickSecondarySession()
		}
		m.relayout()
		return m, nil

	case "f7":
		if m.splitMode {
			m.cycleSecondarySession()
			m.relayout()
		}
		return m, nil

	case "f8":
		m.showBigMap = !m.showBigMap
		return m, nil

	case "f9":
		m.settingsModal = NewSettingsModalWithBackend(m.backend, m.styles)
		return m, nil

	case "alt+s":
		if m.splitMode && m.secondarySession != "" {
			m.activeSession, m.secondarySession = m.secondarySession, m.activeSession
			target := m.activeSession
			m.syncPasswordMode()
			m.relayout()
			return m, func() tea.Msg {
				m.backend.SetActive(target)
				return nil
			}
		}
		return m, nil

	case "alt+left", "ctrl+pgup":
		return m, m.switchTabDelta(-1)

	case "alt+right", "ctrl+pgdown", "shift+tab":
		return m, m.switchTabDelta(1)

	case "alt+1", "alt+2", "alt+3", "alt+4", "alt+5", "alt+6", "alt+7", "alt+8", "alt+9",
		"ctrl+1", "ctrl+2", "ctrl+3", "ctrl+4", "ctrl+5", "ctrl+6", "ctrl+7", "ctrl+8", "ctrl+9":
		idx := int(key[len(key)-1] - '1')
		names := m.backend.SessionNames()
		if idx >= 0 && idx < len(names) {
			target := names[idx]
			m.activeSession = target
			m.syncPasswordMode()
			m.relayout()
			return m, func() tea.Msg {
				m.backend.SetActive(target)
				return nil
			}
		}
		return m, nil

	case "pgup":
		if sv := m.views[m.activeSession]; sv != nil {
			sv.scroll.PageUp()
		}
		return m, nil

	case "pgdown":
		if sv := m.views[m.activeSession]; sv != nil {
			sv.scroll.PageDown()
		}
		return m, nil

	case "shift+home", "ctrl+home", "alt+home":
		if sv := m.views[m.activeSession]; sv != nil {
			sv.scroll.GotoTop()
		}
		return m, nil

	case "shift+end", "ctrl+end", "alt+end":
		if sv := m.views[m.activeSession]; sv != nil {
			sv.scroll.GotoBottom()
		}
		return m, nil

	case "end":
		// Bare End jumps back to live bottom when scrolled up and the input line is empty
		// (when typing text, End keeps moving the cursor to the end of the input line).
		if m.input.Value() == "" {
			if sv := m.views[m.activeSession]; sv != nil && !sv.scroll.AtBottom() {
				sv.scroll.GotoBottom()
				return m, nil
			}
		}

	case "up":
		m.navigateHistory(-1)
		return m, nil

	case "down":
		m.navigateHistory(1)
		return m, nil

	case "enter":
		val := m.input.Value()
		sv := m.ensureView(m.activeSession)
		if strings.TrimSpace(val) != "" && !sv.passwordMode {
			if len(sv.history) == 0 || sv.history[len(sv.history)-1] != val {
				sv.history = append(sv.history, val)
				if len(sv.history) > 500 {
					sv.history = sv.history[1:]
				}
			}
		}
		sv.histIdx = -1
		m.input.Reset()

		target := m.activeSession
		toRun := val
		if m.aiInput && strings.TrimSpace(val) != "" && !strings.HasPrefix(strings.TrimSpace(val), "#") {
			toRun = "#ai " + strings.TrimSpace(val)
		}
		return m, func() tea.Msg {
			m.backend.HandleInput(target, toRun)
			return nil
		}
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *AppModel) navigateHistory(delta int) {
	sv := m.ensureView(m.activeSession)
	if len(sv.history) == 0 {
		return
	}
	if sv.histIdx == -1 {
		if delta < 0 {
			sv.histIdx = len(sv.history) - 1
		} else {
			return
		}
	} else {
		sv.histIdx += delta
		if sv.histIdx < 0 {
			sv.histIdx = 0
		}
		if sv.histIdx >= len(sv.history) {
			sv.histIdx = -1
			m.input.Reset()
			return
		}
	}
	m.input.SetValue(sv.history[sv.histIdx])
	m.input.CursorEnd()
}

func (m *AppModel) switchTabDelta(delta int) tea.Cmd {
	names := m.backend.SessionNames()
	if len(names) <= 1 {
		return nil
	}
	cur := 0
	for i, n := range names {
		if n == m.activeSession {
			cur = i
			break
		}
	}
	next := (cur + delta + len(names)) % len(names)
	target := names[next]
	m.activeSession = target
	m.syncPasswordMode()
	m.relayout()
	return func() tea.Msg {
		m.backend.SetActive(target)
		return nil
	}
}

func (m *AppModel) pickSecondarySession() {
	for _, n := range m.backend.SessionNames() {
		if n != m.activeSession {
			m.secondarySession = n
			return
		}
	}
	m.secondarySession = m.activeSession
}

func (m *AppModel) cycleSecondarySession() {
	names := m.backend.SessionNames()
	if len(names) <= 1 {
		return
	}
	cur := 0
	for i, n := range names {
		if n == m.secondarySession {
			cur = i
			break
		}
	}
	for step := 1; step <= len(names); step++ {
		cand := names[(cur+step)%len(names)]
		if cand != m.activeSession {
			m.secondarySession = cand
			return
		}
	}
}

func (m *AppModel) isVisibleSession(name string) bool {
	if name == m.activeSession {
		return true
	}
	return m.splitMode && name == m.secondarySession
}

func (m *AppModel) syncPasswordMode() {
	sv := m.ensureView(m.activeSession)
	if sv.passwordMode {
		m.input.EchoMode = textinput.EchoPassword
		m.input.EchoCharacter = '•'
	} else {
		m.input.EchoMode = textinput.EchoNormal
	}
}

func (m *AppModel) sidebarWidths() (leftW, rightW, aiW int) {
	if m.width < 90 {
		return 0, 0, 0
	}
	if m.showLeftSidebar {
		leftW = clampInt(m.leftWidth, 14, 60)
	}
	if m.showRightSidebar {
		rightW = clampInt(m.rightWidth, 14, 60)
	}
	if m.showAIDrawer && m.width >= 110 {
		aiW = clampInt(m.aiWidth, 16, 60)
	}
	if m.width-leftW-rightW-aiW < 30 {
		rightW = 0
		if m.width-leftW-aiW < 30 {
			leftW = 0
		}
	}
	return leftW, rightW, aiW
}

func (m *AppModel) searchHeight() int {
	if m.searchMode {
		return 1
	}
	return 0
}

func (m *AppModel) confirmHeight() int {
	if len(m.pendingAI) > 0 {
		return 1
	}
	return 0
}

func (m *AppModel) effectiveMapHeight(bodyH int) int {
	maxH := max(6, bodyH-8)
	return clampInt(m.mapHeight, 3, maxH)
}

func (m *AppModel) commsHeight() int {
	if !m.showComms {
		return 0
	}
	pref := m.commsHeightPref
	if pref < 5 {
		pref = 7
	}
	maxH := max(5, m.height/3)
	return clampInt(pref, 5, maxH)
}

func (m *AppModel) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	leftW, rightW, aiW := m.sidebarWidths()
	centerW := max(20, m.width-leftW-rightW-aiW)

	commsH := m.commsHeight()
	confirmH := m.confirmHeight()
	searchH := m.searchHeight()
	bodyH := max(5, m.height-1-commsH-confirmH-searchH-1-2)

	m.input.SetWidth(max(10, m.width-6))
	m.searchInput.SetWidth(max(10, m.width-42))

	if sv := m.ensureView(m.activeSession); sv != nil && commsH > 0 {
		sv.unreadComms = 0
		sv.commsScroll.SetSize(max(10, m.width-4), max(1, commsH-3))
	}

	if m.splitMode && m.secondarySession != "" && m.secondarySession != m.activeSession {
		pane1W := max(10, centerW/2-2)
		pane2W := max(10, centerW-centerW/2-2)
		sv1 := m.ensureView(m.activeSession)
		sv2 := m.ensureView(m.secondarySession)
		sv1.scroll.SetSize(pane1W, max(1, bodyH-3))
		sv2.scroll.SetSize(pane2W, max(1, bodyH-3))
	} else {
		sv := m.ensureView(m.activeSession)
		sv.scroll.SetSize(max(10, centerW-2), max(1, bodyH-2))
	}
}

func (m *AppModel) applyTheme(name string, persist bool) {
	t, _ := ResolveTheme(name)
	if t.Name == m.theme.Name && !persist {
		return
	}
	m.theme = t
	m.styles = StylesForTheme(t)
	if m.settingsModal != nil {
		m.settingsModal.styles = m.styles
	}
	if persist && m.backend != nil {
		if cfg := m.backend.Config(); cfg != nil {
			cfg.Global.Theme = t.Name
			_ = cfg.Save()
		}
	}
}

func (m *AppModel) View() tea.View {
	t0 := time.Now()
	if m.backend != nil {
		if pt := m.backend.PerfTUI(); pt != nil {
			defer func() {
				pt.RecordViewRender(time.Since(t0))
			}()
		}
	}
	if m.width <= 0 || m.height <= 0 {
		v := tea.NewView("Initializing Abacura...")
		v.AltScreen = true
		ApplyViewTheme(&v, m.theme)
		return v
	}

	if m.settingsModal != nil {
		v := m.settingsModal.View(m.width, m.height)
		ApplyViewTheme(&v, m.theme)
		return v
	}

	if m.showBigMap {
		return m.renderBigMapModal()
	}

	leftW, rightW, aiW := m.sidebarWidths()
	centerW := max(20, m.width-leftW-rightW-aiW)
	commsH := m.commsHeight()
	confirmH := m.confirmHeight()
	searchH := m.searchHeight()
	bodyH := max(5, m.height-1-commsH-confirmH-searchH-1-2)

	activeSV := m.ensureView(m.activeSession)
	hasTileOverlay := (rightW > 0 && activeSV.mapStyle == atlas.MapStyleTiles) ||
		(m.previewImage != nil && (m.gfxProtocol == graphics.ProtocolKitty || m.gfxProtocol == graphics.ProtocolSixel))

	var sections []string
	sections = append(sections, m.renderTabBar())

	if m.showComms {
		commsPane := m.renderCommsBar(commsH)
		if hasTileOverlay {
			commsPane = stampAntiScrollPadding(commsPane, 1)
		}
		sections = append(sections, commsPane)
	}

	var rowParts []string
	bodyY := 1 + commsH
	if leftW > 0 {
		lkey := fmt.Sprintf("%s|%dx%d|%d|%s|%v|%d|%s", m.theme.Name, leftW, bodyH, bodyY, m.dragTarget, hasTileOverlay, activeSV.leftGen, activeSV.vitals.RoomVnum)
		if activeSV.leftPaneKey != lkey {
			leftPane := m.renderLeftSidebar(leftW, bodyH)
			if hasTileOverlay {
				leftPane = stampAntiScrollPadding(leftPane, bodyY)
			}
			activeSV.leftPaneCache = leftPane
			activeSV.leftPaneKey = lkey
		}
		rowParts = append(rowParts, activeSV.leftPaneCache)
	}
	rowParts = append(rowParts, m.renderCenterOutput(centerW, bodyH))
	if rightW > 0 {
		worldVer, roomCount := m.backend.WorldVersion(m.activeSession)
		mapH := m.effectiveMapHeight(bodyH)
		rkey := fmt.Sprintf("%s|%dx%d|%d|%s|%v|%d|%s|%s|%d|%d|%d|%d",
			m.theme.Name, rightW, bodyH, bodyY, m.dragTarget, hasTileOverlay, activeSV.rightGen,
			activeSV.vitals.RoomVnum, activeSV.mapStyle, mapH, m.tileZoom, worldVer, roomCount)
		if activeSV.rightPaneKey != rkey {
			rightPane := m.renderRightSidebar(rightW, bodyH)
			if hasTileOverlay {
				rightPane = stampAntiScrollPadding(rightPane, bodyY)
			}
			activeSV.rightPaneCache = rightPane
			activeSV.rightPaneKey = rkey
		}
		rowParts = append(rowParts, activeSV.rightPaneCache)
	}
	if aiW > 0 {
		rowParts = append(rowParts, m.renderAIDrawer(aiW, bodyH))
	}
	sections = append(sections, lipgloss.JoinHorizontal(lipgloss.Top, rowParts...))

	if len(m.pendingAI) > 0 {
		sections = append(sections, m.renderConfirmBar())
	}
	if m.searchMode {
		sections = append(sections, m.renderSearchBar())
	}
	sections = append(sections, m.renderStatusBar())
	sections = append(sections, m.styles.InputBox.Width(m.width).MaxHeight(2).Render(m.input.View()))

	content := clampLines(lipgloss.JoinVertical(lipgloss.Left, sections...), m.height)
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = fmt.Sprintf("Abacura Go [%s]", m.activeSession)
	ApplyViewTheme(&v, m.theme)

	// Native Kitty/Sixel/HalfBlock image overlays via Bubble Tea v2 View.Images!
	var viewImages []tea.Image
	if rightW > 0 {
		sv := m.ensureView(m.activeSession)
		if sv.mapStyle == atlas.MapStyleTiles && sv.cachedMapImg != nil {
			mapX := leftW + centerW + 2
			mapY := 1 + commsH + 2
			innerW := max(10, rightW-4)
			mapH := m.effectiveMapHeight(bodyH)
			clip := image.Rect(mapX, mapY, mapX+innerW, mapY+mapH)
			viewImages = append(viewImages, tea.Image{
				Image:  sv.cachedMapImg,
				Key:    sv.cachedMapKey,
				X:      mapX,
				Y:      mapY,
				Width:  innerW,
				Height: mapH,
				Clip:   &clip,
			})
		}
	}
	if m.previewImage != nil && (m.gfxProtocol == graphics.ProtocolKitty || m.gfxProtocol == graphics.ProtocolSixel) {
		imgW := min(40, max(10, centerW-4))
		imgH := min(16, max(6, bodyH-4))
		viewImages = append(viewImages, graphics.NativeTeaImage(m.previewImage, leftW+2, 2+commsH, imgW, imgH))
	}
	if len(viewImages) > 0 {
		v.Images = viewImages
	}
	return v
}

func (m *AppModel) renderSearchBar() string {
	sv := m.ensureView(m.activeSession)
	cur, tot, errMsg := sv.scroll.SearchStatus()
	var status string
	if errMsg != "" {
		status = m.styles.CombatBadge.Render("invalid regex")
	} else if strings.TrimSpace(m.searchInput.Value()) == "" {
		status = m.styles.Muted.Render("Enter/Up:Prev  Down:Next  Esc:Close")
	} else if tot == 0 {
		status = m.styles.CombatBadge.Render("0 matches")
	} else {
		status = m.styles.Connected.Render(fmt.Sprintf("%d/%d", cur, tot)) + " " + m.styles.Muted.Render("Enter:Prev Down:Next Esc:Close")
	}
	left := m.searchInput.View()
	innerW := max(10, m.width-2)
	gap := innerW - lipgloss.Width(left) - lipgloss.Width(status)
	var line string
	if gap >= 1 {
		line = left + strings.Repeat(" ", gap) + status
	} else {
		line = left + " " + status
	}
	return m.styles.StatusBar.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(line)
}

func (m *AppModel) renderConfirmBar() string {
	act := m.pendingAI[0]
	msg := fmt.Sprintf("AI CONFIRM (%d pending): %s  [Alt+Y Approve | Alt+N Deny | Ctrl+X Kill]",
		len(m.pendingAI), act.Summary)
	return m.styles.ConfirmBar.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(truncate(msg, max(1, m.width-2)))
}

func (m *AppModel) renderBigMapModal() tea.View {
	sv := m.ensureView(m.activeSession)
	mapW := max(10, m.width-4)
	mapH := max(5, m.height-5) // border(2) + 1-line header + 1-line footer
	modeLabel := string(sv.mapStyle)
	if modeLabel == "" {
		modeLabel = "auto"
	}
	headerStr := fmt.Sprintf("Atlas Map [%s] %s (%s) [%s %dpx] — LClick:Path  RClick:GoTo  t:Tiles  +/-:Zoom  Esc:Close",
		sv.vitals.RoomVnum, sv.vitals.RoomName, sv.vitals.AreaName, modeLabel, m.tileZoom)
	header := m.styles.SidebarTitle.Render(truncate(headerStr, mapW))

	body := m.styles.Muted.Render("(No mapped room vnum yet — move rooms or run `abacura import`)")
	var modalImages []tea.Image
	if sv.vitals.RoomVnum != "" {
		worldVer, _ := m.backend.WorldVersion(m.activeSession)
		if sv.mapStyle == atlas.MapStyleTiles {
			key := fmt.Sprintf("bigmap-%s-%s-%d-%dx%d-%d", m.activeSession, sv.vitals.RoomVnum, worldVer, mapW, mapH, m.tileZoom)
			if m.bigMapKey != key || m.bigMapImg == nil {
				mt0 := time.Now()
				m.bigMapImg = m.backend.RenderMapTile(m.activeSession, sv.vitals.RoomVnum, mapW, mapH, m.tileZoom)
				if pt := m.backend.PerfTUI(); pt != nil {
					pt.RecordMapTileRender(time.Since(mt0))
				}
				m.bigMapKey = key
			}
			if m.bigMapImg != nil {
				body = strings.Repeat("\n", max(0, mapH-1))
				clip := image.Rect(2, 2, 2+mapW, 2+mapH)
				modalImages = []tea.Image{{
					Image:  m.bigMapImg,
					Key:    key,
					X:      2,
					Y:      2,
					Width:  mapW,
					Height: mapH,
					Clip:   &clip,
				}}
			}
		} else {
			tkey := fmt.Sprintf("bigmaptxt-%s-%s-%d-%dx%d-%s-%v", m.activeSession, sv.vitals.RoomVnum, worldVer, mapW, mapH, sv.mapStyle, sv.vitals.Wilderness)
			if m.bigMapTextKey != tkey {
				mt0 := time.Now()
				m.bigMapText = m.backend.RenderMapText(m.activeSession, sv.vitals.RoomVnum, mapW, mapH, sv.mapStyle, sv.vitals.Wilderness)
				if pt := m.backend.PerfTUI(); pt != nil {
					pt.RecordMapTextRender(time.Since(mt0))
				}
				m.bigMapTextKey = tkey
			}
			if m.bigMapText != "" {
				body = m.bigMapText
			}
		}
	}

	bodyBox := lipgloss.NewStyle().Width(mapW).Height(mapH).MaxHeight(mapH).Render(body)
	footerText := m.bigMapStatus
	if footerText == "" {
		footerText = "Click any room to preview path • Right-click (or LClick + Enter) to walk there • Scroll wheel or +/- to zoom"
	}
	footer := m.styles.Muted.Render(truncate(footerText, mapW))
	if m.bigMapSelectVnum != "" {
		footer = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#9ece6a")).Render(truncate(footerText, mapW))
	}

	content := m.styles.ModalBox.Width(m.width).Height(m.height).MaxHeight(m.height).Render(header + "\n" + bodyBox + "\n" + footer)
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = fmt.Sprintf("Abacura Map [%s]", m.activeSession)
	ApplyViewTheme(&v, m.theme)
	if len(modalImages) > 0 {
		v.Images = modalImages
	}
	return v
}

func (m *AppModel) renderTabBar() string {
	names := m.backend.SessionNames()
	var tabs []string
	m.tabBoxes = m.tabBoxes[:0]
	curX := 0
	for i, name := range names {
		sv := m.ensureView(name)
		dot := m.styles.Disconnected.Render("○")
		if sv.connected {
			dot = m.styles.Connected.Render("●")
		}
		label := fmt.Sprintf("%d:%s %s", i+1, dot, name)
		if sv.vitals.InCombat {
			label += " " + m.styles.CombatBadge.Render("⚔")
		}
		if name != m.activeSession {
			if unread := m.backend.SessionUnread(name); unread > 0 {
				label += " " + m.styles.TabBadge.Render(fmt.Sprintf("+%d", unread))
			}
		}
		var rendered string
		if name == m.activeSession {
			rendered = m.styles.TabActive.Render(label)
		} else {
			rendered = m.styles.TabInactive.Render(label)
		}
		w := lipgloss.Width(rendered)
		m.tabBoxes = append(m.tabBoxes, tabHitBox{startX: curX, endX: curX + w, name: name})
		curX += w + 1
		tabs = append(tabs, rendered)
	}
	commsHint := "F4:Comms"
	if actSV := m.views[m.activeSession]; actSV != nil && !m.showComms && actSV.unreadComms > 0 {
		commsHint = m.styles.TabBadge.Render(fmt.Sprintf("F4:Comms(+%d)", actSV.unreadComms))
	}
	updateBadge := ""
	if m.updateAvailable != nil && m.updateAvailable.Available {
		updateBadge = " " + m.styles.TabBadge.Render(fmt.Sprintf("⬆ %s (#update)", m.updateAvailable.TagName))
	}
	rightHints := updateBadge + m.styles.Muted.Render(" F2:L F3:R ") + commsHint + m.styles.Muted.Render(" F5:AI F6:Split F8:Map F9:Setup ")
	left := strings.Join(tabs, " ")
	leftW := lipgloss.Width(left)
	rightW := lipgloss.Width(rightHints)
	var bar string
	if leftW+rightW+1 <= m.width {
		bar = left + strings.Repeat(" ", m.width-leftW-rightW) + rightHints
	} else {
		bar = left
	}
	return m.styles.TabBar.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(bar)
}

func (m *AppModel) renderCommsBar(height int) string {
	sv := m.ensureView(m.activeSession)
	innerW := max(10, m.width-4)
	innerH := max(1, height-3) // border(2) + header(1)
	sv.commsScroll.SetSize(innerW, innerH)

	title := fmt.Sprintf("Comms (F4) — %d msg", len(sv.comms))
	if len(sv.comms) != 1 {
		title += "s"
	}
	if !sv.commsScroll.AtBottom() {
		title += " [SCROLLED]"
	}
	hdr := m.styles.SidebarTitle.Render(title) + " " + m.styles.Muted.Render("(#comms to filter, wheel to scroll, drag border to resize)")

	var body string
	if len(sv.comms) == 0 {
		body = m.styles.Muted.Render("(No channel messages yet — tells, gossip, clan, group & market will appear here)")
	} else {
		body = sv.commsScroll.View()
	}
	return m.styles.CommsBox.Width(m.width).Height(height).MaxHeight(height).Render(hdr + "\n" + body)
}

func (m *AppModel) renderCenterOutput(width, height int) string {
	// If HalfBlock fallback image preview is active, render it cleanly at the top of center pane.
	if m.previewImage != nil && m.gfxProtocol == graphics.ProtocolHalfBlock {
		imgW := max(8, width-4)
		imgH := max(4, height-4)
		hdr := m.styles.SidebarTitle.Render(fmt.Sprintf("Image: %s (Esc to close)", truncate(m.previewPath, max(8, imgW-24))))
		rendered := graphics.RenderHalfBlock(m.previewImage, imgW, imgH)
		return m.styles.PaneActive.Width(width).Height(height).MaxHeight(height).Render(hdr + "\n" + rendered)
	}

	if m.splitMode && m.secondarySession != "" && m.secondarySession != m.activeSession {
		w1 := width / 2
		w2 := width - w1
		sv1 := m.ensureView(m.activeSession)
		sv2 := m.ensureView(m.secondarySession)
		hdr1 := m.styles.SidebarTitle.Render(truncate(fmt.Sprintf("● %s (active)", m.activeSession), max(4, w1-2)))
		hdr2 := m.styles.Muted.Render(truncate(fmt.Sprintf("○ %s (split - F7/Alt+S)", m.secondarySession), max(4, w2-2)))
		p1 := m.styles.PaneActive.Width(w1).Height(height).MaxHeight(height).Render(hdr1 + "\n" + sv1.scroll.View())
		p2 := m.styles.PaneBorder.Width(w2).Height(height).MaxHeight(height).Render(hdr2 + "\n" + sv2.scroll.View())
		return lipgloss.JoinHorizontal(lipgloss.Top, p1, p2)
	}

	sv := m.ensureView(m.activeSession)
	return m.styles.PaneActive.Width(width).Height(height).MaxHeight(height).Render(sv.scroll.View())
}

func (m *AppModel) sidebarStyle(target string) lipgloss.Style {
	if m.dragTarget == target {
		return m.styles.SidebarDrag
	}
	return m.styles.Sidebar
}

func (m *AppModel) renderLeftSidebar(width, height int) string {
	innerW := max(10, width-4)
	box := m.sidebarStyle("left").Width(width).Height(height).MaxHeight(height)

	if custom := m.backend.RenderLeftPanel(m.activeSession, innerW); custom != "" {
		return box.Render(custom)
	}

	sv := m.ensureView(m.activeSession)
	v := sv.vitals
	var b strings.Builder

	b.WriteString(m.styles.SidebarTitle.Render("Character") + "\n")
	if v.Name != "" {
		fmt.Fprintf(&b, "%s\n", v.Name)
		if v.Class != "" || v.Level > 0 {
			fmt.Fprintf(&b, "%s [L%d]\n", v.Class, v.Level)
		}
	} else {
		b.WriteString(m.styles.Muted.Render("(no GMCP/MSDP data)") + "\n")
	}

	b.WriteString("\n" + m.styles.SidebarTitle.Render("Vitals") + "\n")
	b.WriteString(renderGauge("HP", v.HP, v.HPMax, innerW, "#9ece6a") + "\n")
	b.WriteString(renderGauge("MP", v.MP, v.MPMax, innerW, "#7aa2f7") + "\n")
	b.WriteString(renderGauge("SP", v.SP, v.SPMax, innerW, "#e0af68") + "\n")

	if v.InCombat {
		b.WriteString("\n" + m.styles.CombatBadge.Render("⚔ Combat") + "\n")
		fmt.Fprintf(&b, "%s (%d%%)\n", truncate(v.Opponent, innerW-6), v.OpponentPct)
	}

	if v.RoomName != "" || v.AreaName != "" {
		b.WriteString("\n" + m.styles.SidebarTitle.Render("Location") + "\n")
		if v.AreaName != "" {
			fmt.Fprintf(&b, "%s\n", truncate(v.AreaName, innerW))
		}
		if v.RoomName != "" {
			fmt.Fprintf(&b, "%s", truncate(v.RoomName, innerW))
			if v.RoomVnum != "" {
				fmt.Fprintf(&b, " [%s]", v.RoomVnum)
			}
			b.WriteString("\n")
		}
	}

	return box.Render(b.String())
}

func (m *AppModel) renderRightSidebar(width, height int) string {
	sv := m.ensureView(m.activeSession)
	innerW := max(10, width-4)
	box := m.sidebarStyle("right").Width(width).Height(height).MaxHeight(height)
	var b strings.Builder

	worldVer, roomCount := m.backend.WorldVersion(m.activeSession)
	if roomCount > 0 || sv.vitals.RoomVnum != "" {
		mapH := m.effectiveMapHeight(height)
		var mapBody string
		if sv.vitals.RoomVnum != "" {
			if sv.cachedMapVnum != sv.vitals.RoomVnum || sv.cachedMapStyle != sv.mapStyle ||
				sv.cachedMapW != innerW || sv.cachedMapH != mapH || sv.cachedMapVersion != worldVer || sv.cachedMapZoom != m.tileZoom {
				if sv.mapStyle == atlas.MapStyleTiles {
					mt0 := time.Now()
					sv.cachedMapImg = m.backend.RenderMapTile(m.activeSession, sv.vitals.RoomVnum, innerW, mapH, m.tileZoom)
					if pt := m.backend.PerfTUI(); pt != nil {
						pt.RecordMapTileRender(time.Since(mt0))
					}
					sv.cachedMapKey = fmt.Sprintf("map-%s-%d-%dx%d-%d", sv.vitals.RoomVnum, worldVer, innerW, mapH, m.tileZoom)
					sv.cachedMapStr = ""
				} else {
					sv.cachedMapImg = nil
					sv.cachedMapKey = ""
					mt0 := time.Now()
					sv.cachedMapStr = m.backend.RenderMapText(m.activeSession, sv.vitals.RoomVnum, innerW, mapH, sv.mapStyle, sv.vitals.Wilderness)
					if pt := m.backend.PerfTUI(); pt != nil {
						pt.RecordMapTextRender(time.Since(mt0))
					}
				}
				sv.cachedMapVnum = sv.vitals.RoomVnum
				sv.cachedMapStyle = sv.mapStyle
				sv.cachedMapW = innerW
				sv.cachedMapH = mapH
				sv.cachedMapVersion = worldVer
				sv.cachedMapZoom = m.tileZoom
			}
			b.WriteString(m.styles.SidebarTitle.Render(fmt.Sprintf("Map [%s] (F8)", sv.vitals.RoomVnum)) + "\n")
			if sv.mapStyle == atlas.MapStyleTiles && sv.cachedMapImg != nil {
				// Leave blank space for native Bubble Tea v2 tea.Image overlay.
				mapBody = ""
			} else if sv.cachedMapStr != "" {
				mapBody = sv.cachedMapStr
			} else {
				mapBody = m.styles.Muted.Render("(unmapped — move/import)")
			}
		} else {
			sv.cachedMapImg = nil
			b.WriteString(m.styles.SidebarTitle.Render("Map (F8)") + "\n")
			mapBody = m.styles.Muted.Render(fmt.Sprintf("(%d rooms loaded)", roomCount))
		}
		// Pad/clamp map box to exact mapH rows so the vertical drag handle stays aligned!
		b.WriteString(lipgloss.NewStyle().Width(innerW).Height(mapH).MaxHeight(mapH).Render(mapBody) + "\n")
		handleText := makeMapDivider(innerW)
		if m.dragTarget == "map" {
			b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#e0af68")).Render(handleText) + "\n")
		} else {
			b.WriteString(m.styles.Muted.Render(handleText) + "\n")
		}
	}

	if custom := m.backend.RenderRightPanel(m.activeSession, innerW); custom != "" {
		b.WriteString(custom + "\n")
	}

	b.WriteString(m.styles.SidebarTitle.Render("Task Queue") + "\n")
	if len(sv.queue.Tasks) == 0 {
		b.WriteString(m.styles.Muted.Render("(idle)") + "\n")
	} else {
		for i, t := range sv.queue.Tasks {
			if i >= 6 {
				fmt.Fprintf(&b, "... +%d more\n", len(sv.queue.Tasks)-6)
				break
			}
			fmt.Fprintf(&b, "%s %s\n", queueBadge(t.Queue), truncate(t.Cmd, max(4, innerW-2)))
		}
	}

	return box.Render(b.String())
}

var (
	qBadgeUrgent = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#f7768e"))
	qBadgeHeal   = lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a"))
	qBadgeCombat = lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e"))
	qBadgeSwap   = lipgloss.NewStyle().Foreground(lipgloss.Color("#e0af68"))
	qBadgeMove   = lipgloss.NewStyle().Foreground(lipgloss.Color("#7dcfff"))
	qBadgeNco    = lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7"))
	qBadgeAny    = lipgloss.NewStyle().Foreground(lipgloss.Color("#565f89"))
)

func queueBadge(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "priority", "urgent", "emerg":
		return qBadgeUrgent.Render("!")
	case "heal":
		return qBadgeHeal.Render("♥")
	case "combat", "fight", "atk":
		return qBadgeCombat.Render("⚔")
	case "swap", "gear", "eq":
		return qBadgeSwap.Render("⇄")
	case "move", "walk", "travel":
		return qBadgeMove.Render("»")
	case "nco", "craft", "buff":
		return qBadgeNco.Render("⚙")
	default:
		return qBadgeAny.Render("·")
	}
}

func (m *AppModel) renderAIDrawer(width, height int) string {
	sv := m.ensureView(m.activeSession)
	innerW := max(12, width-4)
	box := m.sidebarStyle("ai").Width(width).Height(height).MaxHeight(height)

	mode := m.backend.SessionAutonomy(m.activeSession)

	var b strings.Builder
	title := "AI Copilot"
	if m.aiInput {
		title = "AI Copilot [ACTIVE - Esc]"
	}
	b.WriteString(m.styles.SidebarTitle.Render(title) + "\n")
	b.WriteString(m.styles.Muted.Render(fmt.Sprintf("Mode: %s | Alt+A:Chat | Ctrl+X:Kill", mode)) + "\n\n")

	if len(sv.aiEntries) == 0 && sv.aiStreaming == "" {
		b.WriteString(m.styles.Muted.Render("Click here or Alt+A to chat!\n\nOr try:\n#ai status\n#ai digest comms\n#ai author heal.lua ...\n#ai mode confirm\n#ai agent start <goal>"))
	} else {
		start := max(0, len(sv.aiEntries)-7)
		for _, e := range sv.aiEntries[start:] {
			prefix := "AI"
			switch e.Role {
			case "user":
				prefix = "You"
			case "digest":
				prefix = "Digest"
			case "system":
				prefix = "Sys"
			}
			fmt.Fprintf(&b, "%s %s\n\n", m.styles.SidebarTitle.Render("["+prefix+"]"), truncate(e.Text, max(20, innerW*4)))
		}
		if sv.aiStreaming != "" {
			fmt.Fprintf(&b, "%s %s▌\n", m.styles.SidebarTitle.Render("[AI…]"), truncate(sv.aiStreaming, max(20, innerW*5)))
		}
	}
	return box.Render(b.String())
}

func (m *AppModel) renderStatusBar() string {
	sv := m.ensureView(m.activeSession)
	conn := "DISCONNECTED"
	if sv.connected {
		conn = "CONNECTED"
	}
	aiMode := "ro"
	switch m.backend.SessionAutonomy(m.activeSession) {
	case "confirm":
		aiMode = "confirm"
	case "autonomous":
		aiMode = "AUTO"
	}
	modeTag := ""
	right := "Alt+1..9:Tab  ##:Lua  #ai  #help"
	if m.backend.IsRemote() {
		modeTag = " [DAEMON]"
		right = "Ctrl+Q:Detach  Alt+1..9:Tab  #help"
	}
	if m.copyToast != "" {
		right = m.styles.Connected.Render(m.copyToast)
	} else if !sv.scroll.AtBottom() {
		right = m.styles.TabBadge.Render(fmt.Sprintf("↑ SCROLLBACK %d%% (Esc/End: Live)", sv.scroll.ScrollPercent()))
	}
	left := fmt.Sprintf("Session: %s [%s]%s | AI:%s | Lines: %d | Scroll: %d%%",
		m.activeSession, conn, modeTag, aiMode, sv.scroll.LineCount(), sv.scroll.ScrollPercent())
	innerW := max(1, m.width-2)
	var line string
	if lipgloss.Width(left)+lipgloss.Width(right)+1 <= innerW {
		line = left + strings.Repeat(" ", innerW-lipgloss.Width(left)-lipgloss.Width(right)) + right
	} else {
		line = truncate(left, innerW)
	}
	return m.styles.StatusBar.Width(m.width).MaxWidth(m.width).MaxHeight(1).Render(line)
}

func renderGauge(label string, cur, maxVal, barWidth int, hex string) string {
	if maxVal <= 0 {
		return fmt.Sprintf("%s: --", label)
	}
	pct := float64(cur) / float64(maxVal)
	if pct < 0 {
		pct = 0
	}
	if pct > 1 {
		pct = 1
	}
	w := max(6, barWidth-12)
	fracBlocks := []rune{' ', '▏', '▎', '▍', '▌', '▋', '▊', '▉', '█'}
	exact := pct * float64(w)
	full := int(exact)
	rem := int((exact - float64(full)) * 8.0)
	if full >= w {
		full = w
		rem = 0
	}
	var sb strings.Builder
	sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(strings.Repeat("█", full)))
	empty := w - full
	if rem > 0 && empty > 0 {
		sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(string(fracBlocks[rem])))
		empty--
	}
	if empty > 0 {
		sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#2d344e")).Render(strings.Repeat("░", empty)))
	}
	return fmt.Sprintf("%s %s %3d%%", label, sb.String(), int(pct*100))
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func makeMapDivider(width int) string {
	const label = " ↕ "
	if width <= len(label) {
		return strings.Repeat("─", max(1, width))
	}
	side := (width - len(label)) / 2
	right := width - len(label) - side
	return strings.Repeat("─", side) + label + strings.Repeat("─", right)
}

// 14 standard 1-cell Unicode blank space characters (14x14 = 196 globally unique row signatures).
var antiScrollBlanks = [14]string{
	" ",      // U+0020 SPACE
	"\u00a0", // U+00A0 NO-BREAK SPACE
	"\u2002", // U+2002 EN SPACE
	"\u2003", // U+2003 EM SPACE
	"\u2004", // U+2004 THREE-PER-EM SPACE
	"\u2005", // U+2005 FOUR-PER-EM SPACE
	"\u2006", // U+2006 SIX-PER-EM SPACE
	"\u2007", // U+2007 FIGURE SPACE
	"\u2008", // U+2008 PUNCTUATION SPACE
	"\u2009", // U+2009 THIN SPACE
	"\u200a", // U+200A HAIR SPACE
	"\u202f", // U+202F NARROW NO-BREAK SPACE
	"\u205f", // U+205F MEDIUM MATHEMATICAL SPACE
	"\u2800", // U+2800 BRAILLE PATTERN BLANK
}

// stampAntiScrollPadding replaces the invisible 1-cell left/right padding spaces inside a
// bordered box (CommsBar, Left/Right Sidebars) with globally unique per-row blank Unicode
// spaces (196 distinct combinations keyed by absolute screen row yOffset+i).
// Because ultraviolet's hard-scroll optimizer only seeds scroll hunks from cross-row hash
// matches, ensuring no two screen rows share the same blank signature completely prevents
// CSI S / CSI M / DECSTBM hardware scrolling from shifting or slicing Kitty/Sixel/iTerm2
// map overlays when either the Comms bar or center MUD output scrolls.
func stampAntiScrollPadding(pane string, yOffset int) string {
	lines := strings.Split(pane, "\n")
	n := len(antiScrollBlanks)
	mod := n * n
	for i, line := range lines {
		if i == 0 || i == len(lines)-1 {
			continue
		}
		code := (yOffset + i) % mod
		if code < 0 {
			code += mod
		}
		leftBlank := antiScrollBlanks[code/n]
		rightBlank := antiScrollBlanks[code%n]

		if idx := strings.Index(line, "│"); idx >= 0 {
			pos := idx + len("│")
			for pos < len(line) && line[pos] == '\x1b' {
				end := strings.IndexByte(line[pos:], 'm')
				if end < 0 {
					break
				}
				pos += end + 1
			}
			if pos < len(line) && line[pos] == ' ' {
				line = line[:pos] + leftBlank + line[pos+1:]
			}
		}

		if idx := strings.LastIndex(line, "│"); idx > 0 {
			pos := idx
			for pos > 0 && line[pos-1] == 'm' {
				esc := strings.LastIndexByte(line[:pos], '\x1b')
				if esc < 0 {
					break
				}
				pos = esc
			}
			if pos > 0 && line[pos-1] == ' ' {
				line = line[:pos-1] + rightBlank + line[pos:]
			}
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

func clampLines(s string, maxLines int) string {
	if maxLines <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "\n")
}
