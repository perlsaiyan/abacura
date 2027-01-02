package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/lua"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	_ "github.com/perlsaiyan/abacura/abacura-go/internal/mud/generic"
	_ "github.com/perlsaiyan/abacura/abacura-go/internal/mud/kallisti"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
	"github.com/perlsaiyan/abacura/abacura-go/internal/protocol"
	"github.com/perlsaiyan/abacura/abacura-go/internal/sound"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
	"github.com/perlsaiyan/abacura/abacura-go/internal/telnet"
	"github.com/perlsaiyan/abacura/abacura-go/internal/updater"
	"github.com/perlsaiyan/abacura/abacura-go/internal/version"
)

// UIEventKind identifies updates pushed from the engine to the Bubble Tea TUI.
type UIEventKind int

const (
	UIEventLine UIEventKind = iota
	UIEventComms
	UIEventStateChange
	UIEventSessionCreated
	UIEventSessionSwitch
	UIEventPasswordMode
	UIEventQueueUpdate
	UIEventMapStyle
	UIEventTileZoom
	UIEventAIDrawer
	UIEventAIStreamDelta
	UIEventAIPending
	UIEventImage
	UIEventOpenSetup
	UIEventThemeChange
	UIEventPanelsUpdated
	UIEventQuit
)

// UIEvent is a lightweight message sent from engine goroutines to the TUI.
type UIEvent struct {
	Kind          UIEventKind
	Session       string
	Raw           string
	Stripped      string
	IsPrompt      bool
	IsClient      bool
	CommsSilent   bool
	PasswordOn    bool
	Connected     bool
	Vitals        mud.GenericVitals
	Queue         automation.TaskSnapshot
	MapStyle      atlas.MapStyle
	TileZoom      int
	DrawerEntries []ai.CopilotEntry
	StreamDelta   string
	StreamDone    bool
	PendingAI     []ai.PendingAction
	ImagePath     string
	ThemeName     string
}

type eventSub struct {
	source string
	fn     func(any)
}

// OutputLine is a cached scrollback line in RAM for instant viewport rendering.
type OutputLine struct {
	Timestamp time.Time
	Raw       string
	Stripped  string
	IsClient  bool
}

// CustomPanel is a script-registered sidebar section (via Lua `ui.panel`).
type CustomPanel struct {
	ID     string
	Side   string // "right" (default) or "left"
	Title  string
	Lines  []string
	Order  int
	Source string
}

// Session encapsulates one independent MUD connection, automation stack, Lua VM, and logs.
type Session struct {
	Name    string
	Manager *Manager
	Config  config.SessionConfig

	Adapter  mud.Adapter
	Triggers *automation.TriggerManager
	Aliases  *automation.AliasManager
	Commands *automation.CommandRegistry
	Tickers  *automation.TickerManager
	Queue    *automation.TaskQueue
	GMCP     *protocol.GMCPHandler
	MSDP     *protocol.MSDPHandler
	Lua       *lua.Runtime
	Perf      *perf.SessionMetrics
	Telemetry *ZoneTelemetryTracker

	mu           sync.RWMutex
	connected    bool
	connecting   bool
	passwordMode bool
	lastSendAt   time.Time
	mapStyle     atlas.MapStyle
	world        *atlas.World
	bestiary     *bestiary.Registry
	lastObsMob   string
	lastObsRoom  string
	client       *telnet.Client
	connCancel   context.CancelFunc
	fileLogger   *storage.RotatingFileLogger

	scrollMu   sync.RWMutex
	scrollback []OutputLine
	maxLines   int
	commsLines []OutputLine
	maxComms   int
	unread     int

	evMu         sync.RWMutex
	evSubs       map[string][]eventSub
	lastCharName string
	panels       map[string]CustomPanel

	ctx    context.Context
	cancel context.CancelFunc
}

// Manager orchestrates all active sessions, shared SQLite store, and TUI event channel.
type Manager struct {
	Config *config.Config
	Store  *storage.Store
	AI     *ai.Service
	Sound  *sound.Player
	Perf   *perf.Collector

	mu          sync.RWMutex
	sessions    map[string]*Session
	worlds      map[string]*atlas.World       // ONE shared World per MUD across all sessions!
	bestiaries  map[string]*bestiary.Registry // ONE shared Mob Registry per MUD across all sessions!
	order       []string
	activeName  string
	uiSink      func(UIEvent)
	termWidth   uint16
	termHeight  uint16
	baseCtx     context.Context
	baseCancel  context.CancelFunc
}

// NewManager creates the core multi-session engine.
func NewManager(cfg *config.Config, store *storage.Store, uiSink func(UIEvent)) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		Config:     cfg,
		Store:      store,
		Sound:      sound.NewPlayer(cfg.Global.SoundDir, cfg.Global.SoundPlayer),
		Perf:       perf.NewCollector(),
		sessions:   make(map[string]*Session),
		worlds:     make(map[string]*atlas.World),
		bestiaries: make(map[string]*bestiary.Registry),
		uiSink:     uiSink,
		termWidth:  120,
		termHeight: 40,
		baseCtx:    ctx,
		baseCancel: cancel,
	}

	router := ai.NewRouter(cfg.AI)
	guardrails := ai.NewGuardrails(m.storeDB(), func(pending []ai.PendingAction) {
		m.emitUI(UIEvent{Kind: UIEventAIPending, PendingAI: pending})
	})
	m.AI = ai.NewService(router, guardrails, &managerAIBridge{mgr: m}, func(session string, entries []ai.CopilotEntry) {
		m.emitUI(UIEvent{Kind: UIEventAIDrawer, Session: session, DrawerEntries: entries})
	})

	// Create the default disconnected "null" lobby session.
	m.CreateSession("null", config.SessionConfig{
		MUD:         "generic",
		CommandChar: cfg.Global.CommandChar,
		RingSize:    cfg.Global.RingSize,
		Autonomy:    config.AutonomyReadOnly,
	})
	return m
}

// SetUISink sets or replaces the callback receiving UI events (e.g., tea.Program.Send).
func (m *Manager) SetUISink(fn func(UIEvent)) {
	m.mu.Lock()
	m.uiSink = fn
	m.mu.Unlock()
}

func (m *Manager) emitUI(ev UIEvent) {
	m.mu.RLock()
	sink := m.uiSink
	m.mu.RUnlock()
	if sink != nil {
		sink(ev)
	}
}

// Resize propagates terminal dimensions to all connected sessions via NAWS.
func (m *Manager) Resize(width, height uint16) {
	m.mu.Lock()
	m.termWidth = width
	m.termHeight = height
	list := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.Unlock()

	for _, s := range list {
		s.mu.RLock()
		c := s.client
		s.mu.RUnlock()
		if c != nil {
			_ = c.SendNAWS(width, height)
		}
	}
}

// WorldFor returns (or lazily initializes & loads) the shared in-memory Atlas for mudName.
func (m *Manager) WorldFor(mudName string) *atlas.World {
	if mudName == "" {
		mudName = "generic"
	}
	m.mu.Lock()
	if w, ok := m.worlds[mudName]; ok {
		m.mu.Unlock()
		return w
	}
	var db = m.storeDB()
	w := atlas.NewWorld(mudName, db)
	m.worlds[mudName] = w
	m.mu.Unlock()

	if db != nil {
		// Load existing mapped rooms asynchronously so startup stays instant.
		go func() {
			_, _ = w.LoadFromDB()
		}()
	}
	return w
}

// BestiaryFor returns (or lazily initializes & loads) the shared in-memory Mob Registry for mudName.
func (m *Manager) BestiaryFor(mudName string) *bestiary.Registry {
	if mudName == "" {
		mudName = "generic"
	}
	m.mu.Lock()
	if reg, ok := m.bestiaries[mudName]; ok {
		m.mu.Unlock()
		return reg
	}
	db := m.storeDB()
	reg := bestiary.NewRegistry(mudName, db)
	m.bestiaries[mudName] = reg
	m.mu.Unlock()

	if db != nil {
		go func() {
			_, _ = reg.LoadFromDB()
		}()
	}
	return reg
}

func (m *Manager) storeDB() *sql.DB {
	if m.Store == nil {
		return nil
	}
	return m.Store.DB()
}

// CreateSession initializes a new session (with Lua VM, automation, and loggers) without blocking.
func (m *Manager) CreateSession(name string, sc config.SessionConfig) *Session {
	m.mu.Lock()
	if existing, ok := m.sessions[name]; ok {
		m.mu.Unlock()
		return existing
	}

	if sc.CommandChar == "" {
		sc.CommandChar = m.Config.Global.CommandChar
	}
	if sc.MUD == "" {
		sc.MUD = "generic"
	}

	sctx, scancel := context.WithCancel(m.baseCtx)
	maxLines := m.Config.Global.ScrollbackLines
	if maxLines <= 0 {
		maxLines = 10000
	}

	s := &Session{
		Name:       name,
		Manager:    m,
		Config:     sc,
		Adapter:    mud.Create(sc.MUD),
		Triggers:   automation.NewTriggerManager(),
		Aliases:    automation.NewAliasManager(),
		Commands:   automation.NewCommandRegistry(),
		Tickers:    automation.NewTickerManager(),
		mapStyle:   atlas.MapStyleAuto,
		maxLines:   maxLines,
		maxComms:   1000,
		evSubs:     make(map[string][]eventSub),
		panels:     make(map[string]CustomPanel),
		ctx:        sctx,
		cancel:     scancel,
	}

	// Bind shared World & Mob Registry for this MUD (unlock briefly to avoid recursive lock).
	m.mu.Unlock()
	w := m.WorldFor(sc.MUD)
	s.world = w
	s.bestiary = m.BestiaryFor(sc.MUD)
	if wc, ok := s.Adapter.(mud.WorldConfigurer); ok {
		wc.ConfigureWorld(w)
	}
	m.mu.Lock()

	s.Queue = automation.NewTaskQueue(
		func(cmd, _ string) {
			s.HandleInput(cmd)
		},
		func(snap automation.TaskSnapshot) {
			m.emitUI(UIEvent{
				Kind:    UIEventQueueUpdate,
				Session: s.Name,
				Queue:   snap,
			})
		},
	)
	s.Queue.SetQueueCheck("nco", func() bool { return !s.Vitals().InCombat })
	s.Queue.SetQueueCheck("combat", func() bool { return s.Vitals().InCombat })
	s.Perf = m.Perf.Session(name)
	s.Telemetry = NewZoneTelemetryTracker(m.Store)
	s.Queue.SetMetricsHooks(s.Perf.RecordQueueDispatch, s.Perf.RecordQueueFlush, s.Perf.RecordQueueExpire)
	s.Queue.SetServerQueueFunc(func() int {
		return s.serverQueueDepth()
	})

	s.GMCP = protocol.NewGMCPHandler("Abacura", version.Version, sc.GMCPPackages,
		func(msg protocol.GMCPMessage) {
			if strings.HasPrefix(msg.Package, "Char.") || strings.HasPrefix(msg.Package, "Room.") {
				s.clearPasswordMode()
			}
			if s.Adapter != nil {
				s.Adapter.OnGMCP(msg.Package, msg.Raw, msg.Value)
			}
			if msg.Package == "Char.Combat" || msg.Package == "Char.Status" {
				if msg.Package == "Char.Status" && s.Perf != nil {
					s.Perf.RecordMudQueue(s.serverQueueDepth())
				}
				if msg.Package == "Char.Combat" && s.bestiary != nil {
					s.observeGMCPCombat()
				}
				s.Queue.Notify()
			}
			if msg.Package == "Char.Name" || msg.Package == "Char.Base" || msg.Package == "Char.Vitals" {
				s.checkCharChanged()
			}
			if s.Telemetry != nil && (strings.HasPrefix(msg.Package, "Char.") || msg.Package == "Room.Info") {
				s.Telemetry.OnVitals(s.Vitals(), time.Now())
			}
			s.dispatchEvent("gmcp", map[string]any{"package": msg.Package, "value": msg.Value})
			s.dispatchEvent("gmcp."+msg.Package, msg.Value)
			if strings.EqualFold(msg.Package, "Comm.Channel.Text") {
				if cm, ok := msg.Value.(map[string]any); ok {
					if txt, ok := cm["text"].(string); ok {
						s.AppendComms(txt, telnet.StripANSI(txt), false)
					}
				}
			}
			if strings.EqualFold(msg.Package, "Server") {
				// 2s Server heartbeat (uptime/time/queue/prompt): notify queue if needed,
				// but skip FTS5 log bloat & UI churn (same as MSDP SERVER_TIME/UPTIME).
				s.Queue.Notify()
				return
			}
			if m.Store != nil {
				raw := fmt.Sprintf("!GMCP_%s=%s", msg.Package, string(msg.Raw))
				m.Store.LogAsync(storage.LogEntry{
					Session:  s.Name,
					Context:  s.CurrentRoomContext(),
					Raw:      raw,
					Stripped: raw,
				})
			}
			m.emitUI(UIEvent{
				Kind:      UIEventStateChange,
				Session:   s.Name,
				Connected: s.IsConnected(),
				Vitals:    s.Vitals(),
			})
		},
		func(location string, items []map[string]any) {
			if obs, ok := s.Adapter.(mud.GMCPItemsObserver); ok {
				obs.OnGMCPItems(location, items)
			}
			s.dispatchEvent("gmcp.items", map[string]any{"location": location, "items": items})
			s.dispatchEvent("gmcp.items."+location, items)
		},
	)

	s.MSDP = protocol.NewMSDPHandler(true, func(msg protocol.MSDPMessage) {
		if msg.Variable == "ROOM_VNUM" || msg.Variable == "CHARACTER_NAME" {
			s.clearPasswordMode()
		}
		if s.Adapter != nil {
			s.Adapter.OnMSDP(msg.Variable, msg.Value)
		}
		if strings.EqualFold(msg.Variable, "POSITION") {
			pos := strings.ToLower(strings.TrimSpace(fmt.Sprint(msg.Value)))
			if pos == "menu" || pos == "dead" {
				s.MSDP.SetLocal("QUEUE", "0")
				s.Queue.Notify()
			}
		}
		if strings.EqualFold(msg.Variable, "QUEUE") || strings.EqualFold(msg.Variable, "OPPONENT_NAME") || strings.EqualFold(msg.Variable, "OPPONENT_NUMBER") {
			if strings.EqualFold(msg.Variable, "QUEUE") && s.Perf != nil {
				s.Perf.RecordMudQueue(s.serverQueueDepth())
			}
			s.Queue.Notify()
		}
		if strings.EqualFold(msg.Variable, "CHARACTER_NAME") {
			s.checkCharChanged()
		}
		s.dispatchEvent("msdp", map[string]any{"variable": msg.Variable, "value": msg.Value, "old": msg.OldValue})
		s.dispatchEvent("msdp."+msg.Variable, msg.Value)

		// Skip 1Hz clock heartbeat variables from FTS5 log spam & UI churn.
		switch strings.ToUpper(msg.Variable) {
		case "SERVER_TIME", "UPTIME", "WORLD_TIME":
			return
		}
		if s.Telemetry != nil {
			s.Telemetry.OnVitals(s.Vitals(), time.Now())
		}
		if m.Store != nil {
			raw := fmt.Sprintf("!MSDP_%s=%v", msg.Variable, msg.Value)
			m.Store.LogAsync(storage.LogEntry{
				Session:  s.Name,
				Context:  s.CurrentRoomContext(),
				Raw:      raw,
				Stripped: raw,
			})
		}
		m.emitUI(UIEvent{
			Kind:      UIEventStateChange,
			Session:   s.Name,
			Connected: s.IsConnected(),
			Vitals:    s.Vitals(),
		})
	})

	if name != "null" && sc.LogDir != "" {
		if fl, err := storage.NewRotatingFileLogger(sc.LogDir, name); err == nil {
			s.fileLogger = fl
		}
	}

	s.Lua = lua.NewRuntime(s)
	s.Lua.SetMetrics(s.Perf)
	if ext, ok := s.Adapter.(mud.LuaExtender); ok {
		s.Lua.Extend(ext.RegisterLua)
	}
	s.registerBuiltinCommands()
	s.registerAICommands()
	if initer, ok := s.Adapter.(mud.Initializable); ok {
		initer.InitSession(s)
	}
	if m.AI != nil {
		m.AI.Guardrails.ConfigureSession(name, sc.Autonomy, sc.RateLimitPerSec, sc.BlockedCommands)
	}

	// Register session and release m.mu BEFORE loading Lua scripts so top-level
	// script calls (ui.panel, output, sessions.list -> m.emitUI / m.mu.RLock)
	// can never self-deadlock against CreateSession's write lock!
	m.sessions[name] = s
	m.order = append(m.order, name)
	if m.activeName == "" {
		m.activeName = name
	}
	scriptDirs := append([]string(nil), m.Config.Global.ScriptDirs...)
	m.mu.Unlock()

	// Load configured global script dirs and session-specific Lua scripts.
	for _, dir := range scriptDirs {
		if dir != "" {
			_ = os.MkdirAll(dir, 0o700)
		}
		for _, err := range s.Lua.LoadDir(dir) {
			s.OutputClient(fmt.Sprintf("[lua load error] %v", err))
		}
	}
	for _, sp := range sc.Scripts {
		if err := s.Lua.LoadFile(config.ExpandPath(sp)); err != nil {
			s.OutputClient(fmt.Sprintf("[lua load error] %v", err))
		}
	}
	_ = s.Lua.WatchDirs(scriptDirs, func(path string, err error) {
		if err != nil {
			s.OutputClient(fmt.Sprintf("[lua hot-reload error] %s: %v", path, err))
		} else {
			s.OutputClient(fmt.Sprintf("[lua] hot-reloaded %s", path))
		}
	})

	// Launch event-driven background runners (zero polling when idle).
	go s.Queue.Run(sctx)
	go s.Tickers.Run(sctx)

	m.emitUI(UIEvent{
		Kind:    UIEventSessionCreated,
		Session: name,
	})
	return s
}

// Connect creates (if needed) and connects a named session, switching focus to it.
func (m *Manager) Connect(name, host string, port int, useTLS bool) (*Session, error) {
	return m.ConnectWithMUD(name, host, port, useTLS, "")
}

// ConnectWithMUD connects a session with an optional explicit MUD adapter override (e.g., "kallisti").
func (m *Manager) ConnectWithMUD(name, host string, port int, useTLS bool, mudOverride string) (*Session, error) {
	sc, defined := m.Config.Session(name)
	if host != "" {
		sc.Host = host
	}
	if port > 0 {
		sc.Port = port
	}
	if useTLS {
		sc.TLS = true
	}
	if mudOverride != "" {
		sc.MUD = mudOverride
	} else if !defined && strings.Contains(strings.ToLower(sc.Host), "kallistimud.com") {
		sc.MUD = "kallisti"
	}
	if sc.Host == "" || sc.Port <= 0 {
		if !defined {
			return nil, fmt.Errorf("unknown session %q and no host/port specified", name)
		}
		return nil, fmt.Errorf("session %q is missing host or port in config", name)
	}

	s := m.CreateSession(name, sc)
	s.Config = sc
	m.SetActive(name)
	s.StartConnect()
	return s, nil
}

// SetActive switches the active focused session and resets its unread badge.
func (m *Manager) SetActive(name string) bool {
	m.mu.Lock()
	s, ok := m.sessions[name]
	if !ok {
		m.mu.Unlock()
		return false
	}
	m.activeName = name
	m.mu.Unlock()

	s.ClearUnread()
	m.emitUI(UIEvent{Kind: UIEventSessionSwitch, Session: name})
	return true
}

// Active returns the currently focused session.
func (m *Manager) Active() *Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[m.activeName]
}

// Session returns a session by name.
func (m *Manager) Session(name string) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[name]
	return s, ok
}

// SessionNames returns session names in creation order.
func (m *Manager) SessionNames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, len(m.order))
	copy(out, m.order)
	return out
}

// ReloadAI rebuilds the AI provider router from current Config (hot-reloaded after F9 Settings save).
func (m *Manager) ReloadAI() {
	if m.AI == nil {
		return
	}
	m.AI.Router = ai.NewRouter(m.Config.AI)
}

// OpenSetup notifies the TUI to open the interactive F9 Settings & Session Manager modal.
func (m *Manager) OpenSetup() {
	m.emitUI(UIEvent{Kind: UIEventOpenSetup})
}

// SetTheme updates the configured TUI theme, saves config.toml, and emits a live UI theme change event.
func (m *Manager) SetTheme(name string) {
	if m.Config != nil {
		m.Config.Global.Theme = name
		_ = m.Config.Save()
	}
	m.emitUI(UIEvent{Kind: UIEventThemeChange, ThemeName: name})
}

// SaveLayout stores serialized UI layout state (sidebar widths, map height, zoom) in SQLite kv_state.
func (m *Manager) SaveLayout(layoutJSON string) {
	if m.Store == nil {
		return
	}
	_ = m.Store.SetKV("ui", "layout", layoutJSON)
}

// LoadLayout retrieves persisted UI layout JSON from SQLite kv_state (or "" if none saved).
func (m *Manager) LoadLayout() string {
	if m.Store == nil {
		return ""
	}
	val, ok, err := m.Store.GetKV("ui", "layout")
	if err != nil || !ok {
		return ""
	}
	return val
}

// Shutdown disconnects all sessions, flushes logs, and closes SQLite cleanly.
func (m *Manager) Shutdown() {
	m.mu.RLock()
	list := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.RUnlock()

	for _, s := range list {
		s.Close()
	}
	m.mu.RLock()
	worlds := make([]*atlas.World, 0, len(m.worlds))
	for _, w := range m.worlds {
		worlds = append(worlds, w)
	}
	m.mu.RUnlock()
	for _, w := range worlds {
		w.Close()
	}
	m.baseCancel()
	if m.Store != nil {
		_ = m.Store.Close()
	}
}

// --- Session lifecycle & networking ---

// StartConnect dials the MUD in a background goroutine with optional auto-reconnect backoff.
func (s *Session) StartConnect() {
	s.mu.Lock()
	if s.connecting || s.connected {
		s.mu.Unlock()
		return
	}
	s.connecting = true
	connCtx, connCancel := context.WithCancel(s.ctx)
	s.connCancel = connCancel
	s.mu.Unlock()

	go func() {
		backoff := 2 * time.Second
		for {
			s.OutputClient(fmt.Sprintf("# Connecting to %s:%d (tls=%v)...", s.Config.Host, s.Config.Port, s.Config.TLS))

			s.Manager.mu.RLock()
			w, h := s.Manager.termWidth, s.Manager.termHeight
			s.Manager.mu.RUnlock()

			events := make(chan telnet.Event, 512)
			client := telnet.NewClient(telnet.DialConfig{
				Host:        s.Config.Host,
				Port:        s.Config.Port,
				TLS:         s.Config.TLS,
				TLSInsecure: s.Config.TLSInsecure,
				UseGA:       s.Config.UseGA,
				TermWidth:   w,
				TermHeight:  h,
			}, events)
			client.RegisterHandler(s.GMCP)
			client.RegisterHandler(s.MSDP)

			s.mu.Lock()
			s.client = client
			s.mu.Unlock()

			// Process parsed telnet events concurrently with dialing/reading.
			evDone := make(chan struct{})
			go func() {
				defer close(evDone)
				for ev := range events {
					s.handleTelnetEvent(ev)
				}
			}()

			// Idle-out protection: periodically send a silent keepalive when connected & idle.
			kaStop := make(chan struct{})
			go func() {
				ticker := time.NewTicker(15 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-kaStop:
						return
					case <-connCtx.Done():
						return
					case now := <-ticker.C:
						s.keepaliveCheck(now)
					}
				}
			}()

			err := client.Connect(connCtx)
			close(kaStop)
			close(events)
			<-evDone

			s.mu.Lock()
			s.connected = false
			s.client = nil
			s.mu.Unlock()
			s.clearPasswordMode()
			s.notifyAdapterDisconnect()

			s.Manager.emitUI(UIEvent{
				Kind:      UIEventStateChange,
				Session:   s.Name,
				Connected: false,
				Vitals:    s.Vitals(),
			})

			if connCtx.Err() != nil || !s.Config.AutoReconnect {
				if err != nil && connCtx.Err() == nil {
					s.OutputClient(fmt.Sprintf("# Connection closed: %v", err))
				}
				s.mu.Lock()
				s.connecting = false
				s.mu.Unlock()
				return
			}

			s.OutputClient(fmt.Sprintf("# Disconnected (%v). Reconnecting in %s...", err, backoff))
			select {
			case <-connCtx.Done():
				s.mu.Lock()
				s.connecting = false
				s.mu.Unlock()
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}()
}

// Disconnect terminates the current network connection and disables auto-reconnect loop.
func (s *Session) Disconnect() {
	s.mu.Lock()
	cancel := s.connCancel
	client := s.client
	s.connCancel = nil
	s.connecting = false
	s.connected = false
	s.mu.Unlock()
	s.clearPasswordMode()
	s.notifyAdapterDisconnect()

	if cancel != nil {
		cancel()
	}
	if client != nil {
		_ = client.Close()
	}
	if s.Telemetry != nil {
		s.Telemetry.Flush(time.Now())
	}
}

// Close shuts down the session cleanly.
func (s *Session) Close() {
	s.Disconnect()
	s.cancel()
	if s.Lua != nil {
		s.Lua.Close()
	}
	if s.fileLogger != nil {
		_ = s.fileLogger.Close()
	}
}

func (s *Session) handleTelnetEvent(ev telnet.Event) {
	switch ev.Kind {
	case telnet.EventConnected:
		s.mu.Lock()
		s.connected = true
		s.lastSendAt = time.Now()
		s.mu.Unlock()
		s.OutputClient(fmt.Sprintf("# Connected to %s:%d", s.Config.Host, s.Config.Port))
		s.dispatchEvent("connected", map[string]any{"host": s.Config.Host, "port": s.Config.Port})
		s.Manager.emitUI(UIEvent{
			Kind:      UIEventStateChange,
			Session:   s.Name,
			Connected: true,
			Vitals:    s.Vitals(),
		})

	case telnet.EventDisconnected:
		s.clearPasswordMode()
		s.notifyAdapterDisconnect()
		s.dispatchEvent("disconnected", map[string]any{"error": fmt.Sprint(ev.Err)})

	case telnet.EventPasswordMode:
		s.mu.Lock()
		s.passwordMode = ev.PasswordOn
		s.mu.Unlock()
		s.Manager.emitUI(UIEvent{
			Kind:       UIEventPasswordMode,
			Session:    s.Name,
			PasswordOn: ev.PasswordOn,
		})

	case telnet.EventLine:
		s.processIncomingLine(ev.Text, ev.Stripped, false)

	case telnet.EventPrompt:
		s.processIncomingLine(ev.Text, ev.Stripped, true)
		if s.Adapter != nil {
			s.Adapter.OnPrompt(ev.Text, ev.Stripped)
		}
		s.dispatchEvent("prompt", ev.Stripped)
	}
}

func (s *Session) serverQueueDepth() int {
	if s.MSDP != nil {
		if v, ok := s.MSDP.Value("QUEUE"); ok {
			n, _ := strconv.Atoi(fmt.Sprint(v))
			return n
		}
	}
	if s.GMCP != nil {
		if st, ok := s.GMCP.Value("Char.Status"); ok {
			if m, ok := st.(map[string]any); ok {
				if qv, exists := m["queue"]; exists {
					n, _ := strconv.Atoi(fmt.Sprint(qv))
					return n
				}
			}
		}
	}
	return 0
}

func (s *Session) processIncomingLine(raw, stripped string, isPrompt bool) {
	if s.Perf != nil {
		s.Perf.RecordIncoming(isPrompt, time.Now())
	}
	// Handle MSP !!SOUND(...) cleanly without blocking the socket loop.
	if filename, isMSP := sound.ParseMSP(stripped); isMSP {
		if s.Manager.Sound != nil {
			s.Manager.Sound.PlayAsync(filename)
		}
		return
	}

	ctx := &automation.LineContext{
		Raw:      raw,
		Stripped: stripped,
	}

	// Run linear-time RE2 triggers before display so triggers can gag or highlight.
	s.Triggers.Process(ctx)

	if s.Adapter != nil {
		s.Adapter.OnLine(ctx.Raw, ctx.Stripped)
	}

	// Unlock any TaskQueue entries waiting on a `wait_for` regex barrier (lock-free fast path).
	if s.Queue != nil {
		s.Queue.NotifyLine(ctx.Stripped)
	}

	now := time.Now()
	if s.Telemetry != nil {
		s.Telemetry.OnLine(ctx.Stripped, now)
	}
	if !ctx.Gag {
		s.appendScrollback(OutputLine{
			Timestamp: now,
			Raw:       ctx.Raw,
			Stripped:  ctx.Stripped,
		})
		if s.fileLogger != nil {
			_ = s.fileLogger.WriteLine(now, ctx.Raw, ctx.Stripped)
		}
		if s.Manager.Store != nil {
			s.Manager.Store.LogAsync(storage.LogEntry{
				Session:   s.Name,
				Timestamp: now,
				Context:   s.CurrentRoomContext(),
				Raw:       ctx.Raw,
				Stripped:  ctx.Stripped,
			})
		}
		s.Manager.emitUI(UIEvent{
			Kind:     UIEventLine,
			Session:  s.Name,
			Raw:      ctx.Raw,
			Stripped: ctx.Stripped,
			IsPrompt: isPrompt,
		})
	}
}

// --- Input pipeline ---

// HandleInput parses and executes a user input line (splitting ';', #commands, speedwalk, aliases, MUD send).
func (s *Session) HandleInput(line string) {
	if s.IsPasswordMode() {
		s.SendSecret(line)
		s.clearPasswordMode()
		return
	}

	if strings.TrimSpace(line) == "" {
		if s.IsConnected() {
			s.SendRawCommand("")
		}
		return
	}

	cmdChar := s.Config.CommandChar
	if cmdChar == "" {
		cmdChar = "#"
	}

	// Special case: `## <lua>` shouldn't be split on `;` because Lua code may contain semicolons.
	trimmed := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trimmed, cmdChar+cmdChar) {
		s.OutputClient(trimmed)
		if _, err := s.Commands.Execute(trimmed[len(cmdChar):]); err != nil {
			s.OutputClient(fmt.Sprintf("# Error: %v", err))
		}
		return
	}

	for _, part := range automation.SplitInput(line) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		if strings.HasPrefix(part, cmdChar) {
			s.OutputClient(part)
			cmdBody := part[len(cmdChar):]

			// Cross-session shortcut: `#<session_name> <cmd>`
			if handled, err := s.tryCrossSessionShortcut(cmdBody); handled {
				if err != nil {
					s.OutputClient(fmt.Sprintf("# Error: %v", err))
				}
				continue
			}

			found, err := s.Commands.Execute(cmdBody)
			if err != nil {
				s.OutputClient(fmt.Sprintf("# Error: %v", err))
			} else if !found {
				s.OutputClient(fmt.Sprintf("# Unknown command: %s (try %shelp)", part, cmdChar))
			}
			continue
		}

		// Speedwalk expansion when connected (e.g., 3n2e).
		if s.IsConnected() {
			if steps, ok := automation.ExpandSpeedwalk(part); ok && len(steps) > 1 {
				for _, step := range steps {
					s.SendRawCommand(step)
				}
				continue
			}
		}

		// Alias resolution.
		first, rest, _ := strings.Cut(part, " ")
		if expanded, matched, err := s.Aliases.Resolve(first, strings.TrimSpace(rest)); matched {
			if err != nil {
				s.OutputClient(fmt.Sprintf("# Alias error: %v", err))
			} else if expanded != "" {
				s.HandleInput(expanded)
			}
			continue
		}

		if s.IsConnected() {
			s.SendRawCommand(part)
		} else {
			s.OutputClient(fmt.Sprintf("# Not connected (%s). Use %sconnect <name> <host> <port>", part, cmdChar))
		}
	}
}

func (s *Session) tryCrossSessionShortcut(cmdBody string) (bool, error) {
	target, rest, hasRest := strings.Cut(strings.TrimSpace(cmdBody), " ")
	if target == "" || !hasRest {
		return false, nil
	}
	// Don't hijack registered commands.
	for _, c := range s.Commands.List() {
		if strings.EqualFold(c.Name, target) {
			return false, nil
		}
	}
	dest, ok := s.Manager.Session(target)
	if !ok {
		return false, nil
	}
	dest.HandleInput(strings.TrimSpace(rest))
	return true, nil
}

// --- Scrollback & state helpers ---

func (s *Session) appendScrollback(line OutputLine) {
	s.scrollMu.Lock()
	s.scrollback = append(s.scrollback, line)
	if len(s.scrollback) > s.maxLines {
		drop := len(s.scrollback) - s.maxLines
		s.scrollback = append([]OutputLine(nil), s.scrollback[drop:]...)
	}
	if s.Manager.Active() != s {
		s.unread++
	}
	s.scrollMu.Unlock()
}

// AppendComms records a communication line for the collapsible Comms bar.
// When silent is true (e.g. self-sent chat/yells or ticker spam), the line is recorded
// in the Comms log without incrementing the unread badge counter.
func (s *Session) AppendComms(raw, stripped string, silent bool) {
	s.scrollMu.Lock()
	s.commsLines = append(s.commsLines, OutputLine{
		Timestamp: time.Now(),
		Raw:       raw,
		Stripped:  stripped,
	})
	if len(s.commsLines) > s.maxComms {
		s.commsLines = s.commsLines[len(s.commsLines)-s.maxComms:]
	}
	s.scrollMu.Unlock()

	s.Manager.emitUI(UIEvent{
		Kind:        UIEventComms,
		Session:     s.Name,
		Raw:         raw,
		Stripped:    stripped,
		CommsSilent: silent,
	})
}

// ScrollbackSnapshot returns a copy of buffered lines.
func (s *Session) ScrollbackSnapshot() []OutputLine {
	s.scrollMu.RLock()
	defer s.scrollMu.RUnlock()
	out := make([]OutputLine, len(s.scrollback))
	copy(out, s.scrollback)
	return out
}

// CommsSnapshot returns a copy of buffered comms lines.
func (s *Session) CommsSnapshot() []OutputLine {
	s.scrollMu.RLock()
	defer s.scrollMu.RUnlock()
	out := make([]OutputLine, len(s.commsLines))
	copy(out, s.commsLines)
	return out
}

func (s *Session) UnreadCount() int {
	s.scrollMu.RLock()
	defer s.scrollMu.RUnlock()
	return s.unread
}

func (s *Session) ClearUnread() {
	s.scrollMu.Lock()
	s.unread = 0
	s.scrollMu.Unlock()
}

func (s *Session) IsPasswordMode() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.passwordMode
}

func (s *Session) clearPasswordMode() {
	s.mu.Lock()
	was := s.passwordMode
	s.passwordMode = false
	c := s.client
	s.mu.Unlock()

	if c != nil {
		c.ResetEchoHidden()
	}
	if was {
		s.Manager.emitUI(UIEvent{
			Kind:       UIEventPasswordMode,
			Session:    s.Name,
			PasswordOn: false,
		})
	}
}

func (s *Session) Vitals() mud.GenericVitals {
	if s.Adapter == nil {
		return mud.GenericVitals{}
	}
	return s.Adapter.Vitals()
}

func (s *Session) CurrentRoomContext() string {
	return s.Vitals().RoomVnum
}

func (s *Session) CharName() string {
	return s.Vitals().Name
}

func (s *Session) CharLevel() int {
	return s.Vitals().Level
}

// SetCustomPanel registers or updates a Lua-driven sidebar panel and notifies the TUI.
func (s *Session) SetCustomPanel(id, side, title string, lines []string, order int, source string) {
	if id == "" {
		return
	}
	if side != "left" {
		side = "right"
	}
	cpLines := append([]string(nil), lines...)
	next := CustomPanel{
		ID:     id,
		Side:   side,
		Title:  title,
		Lines:  cpLines,
		Order:  order,
		Source: source,
	}

	s.mu.Lock()
	if s.panels == nil {
		s.panels = make(map[string]CustomPanel)
	}
	prev, existed := s.panels[id]
	changed := !existed || prev.Side != next.Side || prev.Title != next.Title || prev.Order != next.Order || len(prev.Lines) != len(next.Lines)
	if !changed {
		for i := range prev.Lines {
			if prev.Lines[i] != next.Lines[i] {
				changed = true
				break
			}
		}
	}
	s.panels[id] = next
	s.mu.Unlock()

	if changed && s.Manager != nil {
		s.Manager.emitUI(UIEvent{
			Kind:      UIEventStateChange,
			Session:   s.Name,
			Connected: s.IsConnected(),
			Vitals:    s.Vitals(),
		})
	}
}

// ClearCustomPanel removes a custom sidebar panel by ID.
func (s *Session) ClearCustomPanel(id string) {
	s.mu.Lock()
	_, existed := s.panels[id]
	if existed {
		delete(s.panels, id)
	}
	s.mu.Unlock()

	if existed && s.Manager != nil {
		s.Manager.emitUI(UIEvent{
			Kind:      UIEventStateChange,
			Session:   s.Name,
			Connected: s.IsConnected(),
			Vitals:    s.Vitals(),
		})
	}
}

// ClearCustomPanelsBySource removes all custom panels owned by a Lua script source.
func (s *Session) ClearCustomPanelsBySource(source string) int {
	if source == "" {
		return 0
	}
	removed := 0
	s.mu.Lock()
	for id, p := range s.panels {
		if p.Source == source {
			delete(s.panels, id)
			removed++
		}
	}
	s.mu.Unlock()

	if removed > 0 && s.Manager != nil {
		s.Manager.emitUI(UIEvent{
			Kind:      UIEventStateChange,
			Session:   s.Name,
			Connected: s.IsConnected(),
			Vitals:    s.Vitals(),
		})
	}
	return removed
}

// CustomPanels returns a sorted snapshot of custom panels for the requested side ("left" or "right").
func (s *Session) CustomPanels(side string) []CustomPanel {
	if side != "left" {
		side = "right"
	}
	s.mu.RLock()
	out := make([]CustomPanel, 0, len(s.panels))
	for _, p := range s.panels {
		if p.Side == side {
			cp := p
			cp.Lines = append([]string(nil), p.Lines...)
			out = append(out, cp)
		}
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Session) checkCharChanged() {
	v := s.Vitals()
	cur := strings.TrimSpace(v.Name)
	if cur == "" {
		return
	}
	s.mu.Lock()
	prev := s.lastCharName
	if strings.EqualFold(prev, cur) {
		s.mu.Unlock()
		return
	}
	s.lastCharName = cur
	s.mu.Unlock()

	if prev != "" {
		// Switching characters in-session: flush stale tasks queued for the previous character!
		s.Queue.Flush("")
	}
	s.dispatchEvent("char.changed", map[string]any{
		"old":   prev,
		"name":  cur,
		"class": v.Class,
		"level": v.Level,
	})
}

// CompleteInput returns sorted tab-completion candidates for the current input line:
// #commands, #session/<session> names, aliases, and Atlas location bookmarks for #travel/#goto/#room.
func (s *Session) CompleteInput(line string) []string {
	cmdChar := s.Config.CommandChar
	if cmdChar == "" {
		cmdChar = "#"
	}
	trimmed := strings.TrimLeft(line, " \t")
	if trimmed == "" {
		return nil
	}

	var candidates []string
	seen := make(map[string]struct{})
	add := func(cand string) {
		if _, ok := seen[cand]; ok {
			return
		}
		seen[cand] = struct{}{}
		candidates = append(candidates, cand)
	}

	lower := strings.ToLower(trimmed)

	// Second-token completion for `#session <name>`, `#connect <name>`, `#travel/#goto/#room <dest>`.
	if strings.HasPrefix(trimmed, cmdChar) && strings.Contains(trimmed, " ") {
		cmdWord, rest, _ := strings.Cut(trimmed[len(cmdChar):], " ")
		argPrefix := strings.ToLower(strings.TrimSpace(rest))
		switch strings.ToLower(cmdWord) {
		case "session":
			for _, name := range s.Manager.SessionNames() {
				if strings.HasPrefix(strings.ToLower(name), argPrefix) {
					add(cmdChar + cmdWord + " " + name)
				}
			}
		case "connect":
			s.Manager.Config.Session("") // ensure initialized
			for name := range s.Manager.Config.Sessions {
				if strings.HasPrefix(strings.ToLower(name), argPrefix) {
					add(cmdChar + cmdWord + " " + name)
				}
			}
		case "travel", "goto", "room":
			if s.world != nil {
				for _, loc := range s.world.ListLocations() {
					full := loc.Category + "." + loc.Name
					if strings.HasPrefix(strings.ToLower(full), argPrefix) || strings.HasPrefix(strings.ToLower(loc.Name), argPrefix) {
						add(cmdChar + cmdWord + " " + full)
					}
				}
			}
		case "ai":
			for _, sub := range []string{"status", "mode read-only", "mode confirm", "mode autonomous", "digest comms", "author ", "agent start ", "agent stop", "approve", "deny", "kill"} {
				if strings.HasPrefix(sub, argPrefix) {
					add(cmdChar + "ai " + sub)
				}
			}
		case "map":
			for _, sub := range []string{"tiles", "auto", "3x3", "5x3", "1x1", "wilderness", "zoom 16", "zoom 24", "zoom 32"} {
				if strings.HasPrefix(sub, argPrefix) {
					add(cmdChar + "map " + sub)
				}
			}
		}
		sort.Strings(candidates)
		return candidates
	}

	// First-token completion: #commands & #<session> shortcuts.
	if strings.HasPrefix(trimmed, cmdChar) {
		prefix := strings.ToLower(trimmed[len(cmdChar):])
		for _, c := range s.Commands.List() {
			if strings.HasPrefix(strings.ToLower(c.Name), prefix) {
				add(cmdChar + c.Name)
			}
		}
		for _, name := range s.Manager.SessionNames() {
			if strings.HasPrefix(strings.ToLower(name), prefix) {
				add(cmdChar + name + " ")
			}
		}
		sort.Strings(candidates)
		return candidates
	}

	// Alias completion for non-command words.
	for _, a := range s.Aliases.List() {
		if strings.HasPrefix(strings.ToLower(a.Name), lower) {
			add(a.Name)
		}
	}
	sort.Strings(candidates)
	return candidates
}

// World returns the shared Atlas graph for this session's MUD.
func (s *Session) World() *atlas.World {
	return s.world
}

// Bestiary returns the shared MUD-scoped mob registry for this session's MUD.
func (s *Session) Bestiary() *bestiary.Registry {
	return s.bestiary
}

// observeGMCPCombat passively records generic combat opponent sightings into the shared
// mob registry (debounced per opponent+room so combat rounds never spam SQLite).
func (s *Session) observeGMCPCombat() {
	if s.bestiary == nil {
		return
	}
	v := s.Vitals()
	opp := strings.TrimSpace(v.Opponent)
	if !v.InCombat || opp == "" {
		s.mu.Lock()
		s.lastObsMob = ""
		s.mu.Unlock()
		return
	}
	key := bestiary.NormalizeKey(opp)
	if key == "" {
		return
	}
	vnum := strings.TrimSpace(v.RoomVnum)
	s.mu.Lock()
	dup := (s.lastObsMob == key && s.lastObsRoom == vnum)
	if !dup {
		s.lastObsMob = key
		s.lastObsRoom = vnum
	}
	s.mu.Unlock()
	if dup {
		return
	}
	s.bestiary.Observe(bestiary.Observation{
		Name:     opp,
		RoomVnum: vnum,
		AreaName: v.AreaName,
	})
}

// SessionConfig returns a copy of this session's configuration (used by auto-login adapters).
func (s *Session) SessionConfig() config.SessionConfig {
	return s.Config
}

func (s *Session) notifyAdapterDisconnect() {
	if s.MSDP != nil {
		s.MSDP.Reset()
	}
	if s.GMCP != nil {
		s.GMCP.Reset()
	}
	if co, ok := s.Adapter.(mud.ConnectionObserver); ok {
		co.OnDisconnect()
	}
	if s.Queue != nil {
		s.Queue.Notify()
	}
}

// keepaliveCheck sends a silent keepalive command if the session has been idle in-game
// longer than Config.KeepaliveSeconds. Returns true if a keepalive was sent.
func (s *Session) keepaliveCheck(now time.Time) bool {
	s.mu.RLock()
	connected := s.connected
	c := s.client
	pw := s.passwordMode
	lastSend := s.lastSendAt
	intervalSec := s.Config.KeepaliveSeconds
	cmd := s.Config.KeepaliveCommand
	mudKind := s.Config.MUD
	s.mu.RUnlock()

	if !connected || c == nil || pw || intervalSec <= 0 {
		return false
	}
	if lastSend.IsZero() {
		s.mu.Lock()
		if s.lastSendAt.IsZero() {
			s.lastSendAt = now
		}
		s.mu.Unlock()
		return false
	}
	if now.Sub(lastSend) < time.Duration(intervalSec)*time.Second {
		return false
	}
	// Never send a blank Enter at Kallisti login/password prompts or account menu.
	if strings.EqualFold(mudKind, "kallisti") {
		v := s.Vitals()
		if v.RoomVnum == "" || v.HPMax <= 0 {
			return false
		}
	}
	if err := c.SendLine(cmd); err != nil {
		return false
	}
	s.mu.Lock()
	s.lastSendAt = now
	s.mu.Unlock()
	return true
}

// SendSecret writes a sensitive string (such as an account password or bare Enter) directly to the socket
// without echoing it to scrollback or recording it in SQLite or rotating file logs.
func (s *Session) SendSecret(secret string) {
	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return
	}
	_ = c.SendLine(secret)
	s.mu.Lock()
	s.lastSendAt = time.Now()
	s.mu.Unlock()
	s.clearPasswordMode()
}

// SetMapStyle updates the preferred minimap rendering style for this session.
func (s *Session) SetMapStyle(style atlas.MapStyle) {
	s.mu.Lock()
	s.mapStyle = style
	s.mu.Unlock()
	s.Manager.emitUI(UIEvent{
		Kind:     UIEventMapStyle,
		Session:  s.Name,
		MapStyle: style,
	})
}

// SetTileZoom updates the pixel-tile size (e.g., 16, 24, 32) for `#map tiles`.
func (s *Session) SetTileZoom(px int) {
	s.Manager.emitUI(UIEvent{
		Kind:     UIEventTileZoom,
		Session:  s.Name,
		TileZoom: px,
	})
}

// DispatchEvent forwards a structured MUD-adapter event (e.g. travel.progress, kallisti.sell) to Lua subscribers.
func (s *Session) DispatchEvent(eventType string, data any) {
	s.dispatchEvent(eventType, data)
}

func (s *Session) MapStyle() atlas.MapStyle {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mapStyle
}

// --- lua.Host interface implementation ---

func (s *Session) SessionName() string { return s.Name }

func (s *Session) IsConnected() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.connected
}

func (s *Session) SendRawCommand(cmd string) {
	s.mu.RLock()
	c := s.client
	pw := s.passwordMode
	s.mu.RUnlock()

	if c == nil {
		s.OutputClient("# Not connected.")
		return
	}
	if err := c.SendLine(cmd); err != nil {
		s.OutputClient(fmt.Sprintf("# Send failed: %v", err))
		return
	}
	s.mu.Lock()
	s.lastSendAt = time.Now()
	s.mu.Unlock()
	if s.Perf != nil {
		s.Perf.RecordCommandSent(s.serverQueueDepth(), time.Now())
	}
	if !pw && cmd != "" {
		if co, ok := s.Adapter.(mud.CommandObserver); ok {
			co.OnCommandSent(cmd)
		}
	}
	if !pw && cmd != "" {
		// Echo user command in subtle italic gray.
		echo := "\x1b[3;90m» " + cmd + "\x1b[0m"
		s.appendScrollback(OutputLine{
			Timestamp: time.Now(),
			Raw:       echo,
			Stripped:  "» " + cmd,
			IsClient:  true,
		})
		s.Manager.emitUI(UIEvent{
			Kind:     UIEventLine,
			Session:  s.Name,
			Raw:      echo,
			Stripped: "» " + cmd,
			IsClient: true,
		})
	}
}

func (s *Session) OutputClient(text string) {
	for _, line := range strings.Split(text, "\n") {
		raw := "\x1b[36m" + line + "\x1b[0m"
		s.appendScrollback(OutputLine{
			Timestamp: time.Now(),
			Raw:       raw,
			Stripped:  line,
			IsClient:  true,
		})
		s.Manager.emitUI(UIEvent{
			Kind:     UIEventLine,
			Session:  s.Name,
			Raw:      raw,
			Stripped: line,
			IsClient: true,
		})
	}
}

func (s *Session) AddTrigger(t *automation.Trigger) (string, error) { return s.Triggers.Add(t) }
func (s *Session) RemoveTriggersBySource(src string) int           { return s.Triggers.RemoveBySource(src) }
func (s *Session) SetAlias(a *automation.Alias)                    { s.Aliases.Set(a) }
func (s *Session) RemoveAliasesBySource(src string) int            { return s.Aliases.RemoveBySource(src) }
func (s *Session) RegisterCommand(c *automation.Command)           { s.Commands.Register(c) }
func (s *Session) RemoveCommandsBySource(src string) int           { return s.Commands.RemoveBySource(src) }
func (s *Session) AddTicker(t *automation.Ticker) string           { return s.Tickers.Add(t) }
func (s *Session) RemoveTickersBySource(src string) int            { return s.Tickers.RemoveBySource(src) }
func (s *Session) EnqueueTask(t automation.Task) uint64            { return s.Queue.Add(t) }
func (s *Session) EnqueueChain(tasks ...automation.Task) []uint64  { return s.Queue.AddChain(tasks...) }
func (s *Session) FlushQueue(q string) int                         { return s.Queue.Flush(q) }
func (s *Session) RemoveQueuedCmd(cmd string) int                  { return s.Queue.RemoveByCmd(cmd) }
func (s *Session) QueueLen(queueName string) int {
	tasks := s.Queue.Snapshot().Tasks
	q := strings.ToLower(strings.TrimSpace(queueName))
	if q == "" {
		return len(tasks)
	}
	n := 0
	for _, t := range tasks {
		tq := strings.ToLower(strings.TrimSpace(t.Queue))
		if q == "active" {
			if tq != "nco" && tq != "move" {
				n++
			}
		} else if tq == q {
			n++
		}
	}
	return n
}
func (s *Session) GMCPValue(pkg string) (any, bool)                { return s.GMCP.Value(pkg) }
func (s *Session) GMCPItems(loc string) []map[string]any           { return s.GMCP.Items(loc) }
func (s *Session) SendGMCP(pkg string, payload any) error {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return fmt.Errorf("empty gmcp package")
	}
	s.mu.RLock()
	c := s.client
	g := s.GMCP
	s.mu.RUnlock()
	if c == nil || g == nil {
		return fmt.Errorf("session not connected")
	}
	return g.Send(c.WriteRaw, pkg, payload)
}
func (s *Session) MSDPValue(v string) (any, bool)                  { return s.MSDP.Value(v) }
func (s *Session) ListSessions() []string                          { return s.Manager.SessionNames() }

func (s *Session) GetKV(key string) (string, bool, error) {
	if s.Manager.Store == nil {
		return "", false, nil
	}
	return s.Manager.Store.GetKV("session:"+s.Name, key)
}

func (s *Session) SetKV(key, val string) error {
	if s.Manager.Store == nil {
		return nil
	}
	return s.Manager.Store.SetKV("session:"+s.Name, key, val)
}

func (s *Session) GetScopedKV(scope, key string) (string, bool, error) {
	if s.Manager.Store == nil {
		return "", false, nil
	}
	return s.Manager.Store.GetKV(scope, key)
}

func (s *Session) SetScopedKV(scope, key, val string) error {
	if s.Manager.Store == nil {
		return nil
	}
	return s.Manager.Store.SetKV(scope, key, val)
}

func (s *Session) SendToSession(target, line string) error {
	dest, ok := s.Manager.Session(target)
	if !ok {
		return fmt.Errorf("unknown session %q", target)
	}
	dest.HandleInput(line)
	return nil
}

func (s *Session) SubscribeEvent(eventType, source string, fn func(any)) {
	s.evMu.Lock()
	s.evSubs[eventType] = append(s.evSubs[eventType], eventSub{source: source, fn: fn})
	s.evMu.Unlock()
}

func (s *Session) UnsubscribeEventsBySource(source string) int {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	removed := 0
	for k, subs := range s.evSubs {
		kept := subs[:0]
		for _, sub := range subs {
			if sub.source == source {
				removed++
				continue
			}
			kept = append(kept, sub)
		}
		s.evSubs[k] = kept
	}
	return removed
}

func (s *Session) dispatchEvent(eventType string, payload any) {
	s.evMu.RLock()
	subs := append([]eventSub(nil), s.evSubs[eventType]...)
	s.evMu.RUnlock()
	for _, sub := range subs {
		if sub.fn != nil {
			sub.fn(payload)
		}
	}
}

// --- Built-in #commands ---

func (s *Session) registerBuiltinCommands() {
	s.Commands.Register(&automation.Command{
		Name:        "help",
		Description: "List available client commands",
		Handler: func(args string) error {
			var b strings.Builder
			b.WriteString("Abacura Go Commands:\n")
			for _, c := range s.Commands.List() {
				fmt.Fprintf(&b, "  %-14s %s\n", "#"+c.Name, c.Description)
			}
			b.WriteString("  #<session> cmd Send command directly to another session\n")
			b.WriteString("  ## <lua>       Evaluate Lua expression in this session\n")
			s.OutputClient(strings.TrimRight(b.String(), "\n"))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "connect",
		Description: "Connect to a MUD: #connect <name> [host] [port] [tls|kallisti]",
		Handler: func(args string) error {
			fields := strings.Fields(args)
			if len(fields) == 0 {
				return fmt.Errorf("usage: #connect <name> [host] [port] [tls|kallisti]")
			}
			name := fields[0]
			var host, mudName string
			var port int
			var useTLS bool
			if len(fields) >= 2 {
				host = fields[1]
			}
			if len(fields) >= 3 {
				p, err := strconv.Atoi(fields[2])
				if err != nil {
					return fmt.Errorf("invalid port %q", fields[2])
				}
				port = p
			}
			for _, extra := range fields[min(3, len(fields)):] {
				if strings.EqualFold(extra, "tls") {
					useTLS = true
				} else {
					mudName = strings.ToLower(extra)
				}
			}
			_, err := s.Manager.ConnectWithMUD(name, host, port, useTLS, mudName)
			return err
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "disconnect",
		Description: "Disconnect current session",
		Handler: func(args string) error {
			s.Disconnect()
			s.OutputClient("# Disconnected.")
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "session",
		Description: "List sessions or switch: #session [name]",
		Handler: func(args string) error {
			name := strings.TrimSpace(args)
			if name == "" {
				var b strings.Builder
				b.WriteString("Sessions:\n")
				active := s.Manager.Active()
				for _, n := range s.Manager.SessionNames() {
					ses, _ := s.Manager.Session(n)
					mark := "  "
					if active != nil && active.Name == n {
						mark = "> "
					}
					status := "disconnected"
					if ses.IsConnected() {
						status = "connected"
					}
					addr := "lobby"
					if ses.Config.Host != "" {
						addr = fmt.Sprintf("%s:%d", ses.Config.Host, ses.Config.Port)
					}
					fmt.Fprintf(&b, "%s%-14s %-24s [%s]\n", mark, n, addr, status)
				}
				s.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}
			if !s.Manager.SetActive(name) {
				return fmt.Errorf("unknown session %q", name)
			}
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "all",
		Description: "Broadcast a command to all connected sessions: #all <cmd>",
		Handler: func(args string) error {
			if strings.TrimSpace(args) == "" {
				return fmt.Errorf("usage: #all <command>")
			}
			count := 0
			for _, n := range s.Manager.SessionNames() {
				ses, _ := s.Manager.Session(n)
				if ses.IsConnected() {
					ses.HandleInput(args)
					count++
				}
			}
			s.OutputClient(fmt.Sprintf("# Broadcast to %d connected session(s).", count))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "#",
		Description: "Evaluate Lua code in this session: ## <expr>",
		Handler: func(args string) error {
			res, err := s.Lua.Eval(args)
			if err != nil {
				return err
			}
			if res != "" {
				s.OutputClient("=> " + res)
			}
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "stats",
		Description: "Cross-zone XP/hr, Gold/hr & kill telemetry: #stats [live|today|all|<char>|reset]",
		Handler: func(args string) error {
			if s.Telemetry == nil {
				s.OutputClient("# [stats] Telemetry unavailable.")
				return nil
			}
			s.OutputClient(s.Telemetry.FormatReport(args))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "bench",
		Description: "Alias for #stats: #bench [live|today|all|<char>|reset]",
		Handler: func(args string) error {
			if s.Telemetry == nil {
				s.OutputClient("# [stats] Telemetry unavailable.")
				return nil
			}
			s.OutputClient(s.Telemetry.FormatReport(args))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "reload",
		Description: "Hot-reload config and Lua scripts",
		Handler: func(args string) error {
			if err := s.Manager.Config.Reload(); err != nil {
				s.OutputClient(fmt.Sprintf("# Config reload warning: %v", err))
			}
			reloaded, errs := s.Lua.ReloadAll(true)
			for _, err := range errs {
				s.OutputClient(fmt.Sprintf("# Lua reload error: %v", err))
			}
			// Re-arm symlink-aware fsnotify watchers in case script_dirs were re-linked or added.
			_ = s.Lua.WatchDirs(s.Manager.Config.Global.ScriptDirs, func(path string, err error) {
				if err != nil {
					s.OutputClient(fmt.Sprintf("[lua hot-reload error] %s: %v", path, err))
				} else {
					s.OutputClient(fmt.Sprintf("[lua] hot-reloaded %s", path))
				}
			})
			s.OutputClient(fmt.Sprintf("# Reloaded config and %d Lua script(s).", len(reloaded)))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "keepalive",
		Description: "Idle-out protection: #keepalive [status|off|<seconds> [command]]",
		Handler: func(args string) error {
			trimmed := strings.TrimSpace(args)
			if trimmed == "" || strings.EqualFold(trimmed, "status") {
				s.mu.RLock()
				sec := s.Config.KeepaliveSeconds
				cmd := s.Config.KeepaliveCommand
				last := s.lastSendAt
				s.mu.RUnlock()
				if sec <= 0 {
					s.OutputClient("# Keepalive: OFF (set with `#keepalive <seconds> [cmd]`).")
					return nil
				}
				idleStr := "n/a"
				if !last.IsZero() {
					idleStr = time.Since(last).Round(time.Second).String()
				}
				cmdDesc := "<newline>"
				if cmd != "" {
					cmdDesc = fmt.Sprintf("%q", cmd)
				}
				s.OutputClient(fmt.Sprintf("# Keepalive: ON every %ds (cmd=%s, idle=%s).", sec, cmdDesc, idleStr))
				return nil
			}
			fields := strings.Fields(trimmed)
			if strings.EqualFold(fields[0], "off") || fields[0] == "0" {
				s.mu.Lock()
				s.Config.KeepaliveSeconds = -1
				s.mu.Unlock()
				s.OutputClient("# Keepalive: OFF.")
				return nil
			}
			sec, err := strconv.Atoi(fields[0])
			if err != nil || sec < 30 {
				return fmt.Errorf("usage: #keepalive [status|off|<seconds>=30+ [command]]")
			}
			cmd := ""
			if len(fields) > 1 {
				cmd = strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
			}
			s.mu.Lock()
			s.Config.KeepaliveSeconds = sec
			if len(fields) > 1 {
				s.Config.KeepaliveCommand = cmd
			}
			s.mu.Unlock()
			cmdDesc := "<newline>"
			if s.Config.KeepaliveCommand != "" {
				cmdDesc = fmt.Sprintf("%q", s.Config.KeepaliveCommand)
			}
			s.OutputClient(fmt.Sprintf("# Keepalive: ON every %ds (cmd=%s).", sec, cmdDesc))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "alias",
		Description: "List or set alias: #alias [name] [expansion]",
		Handler: func(args string) error {
			if strings.TrimSpace(args) == "" {
				list := s.Aliases.List()
				if len(list) == 0 {
					s.OutputClient("# No aliases defined.")
					return nil
				}
				var b strings.Builder
				b.WriteString("Aliases:\n")
				for _, a := range list {
					fmt.Fprintf(&b, "  %-12s -> %s\n", a.Name, a.Expansion)
				}
				s.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}
			name, exp, found := strings.Cut(strings.TrimSpace(args), " ")
			if !found {
				if s.Aliases.Remove(name) {
					s.OutputClient(fmt.Sprintf("# Removed alias %q.", name))
				} else {
					s.OutputClient(fmt.Sprintf("# Alias %q not found.", name))
				}
				return nil
			}
			s.Aliases.Set(&automation.Alias{Name: name, Expansion: strings.TrimSpace(exp), Source: "user"})
			s.OutputClient(fmt.Sprintf("# Alias %q -> %q", name, strings.TrimSpace(exp)))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "action",
		Description: "List triggers or add quick trigger: #action [pattern :: command]",
		Handler: func(args string) error {
			if strings.TrimSpace(args) == "" {
				list := s.Triggers.List()
				if len(list) == 0 {
					s.OutputClient("# No triggers registered.")
					return nil
				}
				var b strings.Builder
				b.WriteString("Triggers:\n")
				for _, t := range list {
					fmt.Fprintf(&b, "  [%3d] %-12s /%s/ (%s)\n", t.Priority, t.ID, t.Pattern, t.Source)
				}
				s.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}
			pat, cmd, ok := strings.Cut(args, "::")
			if !ok {
				return fmt.Errorf("usage: #action <regex> :: <command>")
			}
			pat = strings.TrimSpace(pat)
			cmd = strings.TrimSpace(cmd)
			id, err := s.Triggers.Add(&automation.Trigger{
				Source:  "user",
				Pattern: pat,
				Callback: func(_ *automation.LineContext, _ []string) {
					s.HandleInput(cmd)
				},
			})
			if err != nil {
				return err
			}
			s.OutputClient(fmt.Sprintf("# Added trigger %s: /%s/ -> %s", id, pat, cmd))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "queue",
		Description: "View, add, or flush priority task queue: #queue [flush | <q> <cmd>]",
		Handler: func(args string) error {
			trimmed := strings.TrimSpace(args)
			if trimmed == "" {
				snap := s.Queue.Snapshot()
				if len(snap.Tasks) == 0 {
					s.OutputClient("# Queue is empty.")
					return nil
				}
				var b strings.Builder
				b.WriteString("Task Queue:\n")
				for _, t := range snap.Tasks {
					fmt.Fprintf(&b, "  #%-4d [%-8s p=%2d] %s (dur=%s)\n", t.ID, t.Queue, t.Priority, t.Cmd, t.Duration)
				}
				s.OutputClient(strings.TrimRight(b.String(), "\n"))
				return nil
			}
			if strings.HasPrefix(trimmed, "flush") {
				q := strings.TrimSpace(strings.TrimPrefix(trimmed, "flush"))
				n := s.Queue.Flush(q)
				s.OutputClient(fmt.Sprintf("# Flushed %d task(s).", n))
				return nil
			}
			q, cmd, ok := strings.Cut(trimmed, " ")
			if !ok {
				return fmt.Errorf("usage: #queue <queue_name> <command>")
			}
			id := s.Queue.Add(automation.Task{
				Cmd:      strings.TrimSpace(cmd),
				Queue:    q,
				Duration: automation.DefaultTaskDuration,
				Tag:      "user",
			})
			s.OutputClient(fmt.Sprintf("# Queued #%d [%s]: %s", id, q, strings.TrimSpace(cmd)))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "search",
		Description: "Full-text FTS5 log search: #search <query>",
		Handler: func(args string) error {
			if s.Manager.Store == nil {
				return fmt.Errorf("storage not enabled")
			}
			s.Manager.Store.Flush()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			entries, err := s.Manager.Store.SearchLogs(ctx, s.Name, args, 25)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				s.OutputClient("# No matching log entries.")
				return nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Search results for %q (%d):\n", args, len(entries))
			for _, e := range entries {
				fmt.Fprintf(&b, "  [%s] %s\n", e.Timestamp.Format("15:04:05"), e.Stripped)
			}
			s.OutputClient(strings.TrimRight(b.String(), "\n"))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "gmcp",
		Description: "Inspect cached GMCP packages: #gmcp [package]",
		Handler: func(args string) error {
			pkg := strings.TrimSpace(args)
			if pkg == "" {
				snap := s.GMCP.Snapshot()
				keys := make([]string, 0, len(snap))
				for k := range snap {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				s.OutputClient("GMCP Packages: " + strings.Join(keys, ", "))
				return nil
			}
			v, ok := s.GMCP.Value(pkg)
			if !ok {
				return fmt.Errorf("GMCP package %q not received", pkg)
			}
			b, _ := json.MarshalIndent(v, "", "  ")
			s.OutputClient(fmt.Sprintf("GMCP %s:\n%s", pkg, string(b)))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "msdp",
		Description: "Inspect cached MSDP variables: #msdp [var]",
		Handler: func(args string) error {
			key := strings.TrimSpace(args)
			if key == "" {
				snap := s.MSDP.Snapshot()
				keys := make([]string, 0, len(snap))
				for k := range snap {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				s.OutputClient("MSDP Variables: " + strings.Join(keys, ", "))
				return nil
			}
			v, ok := s.MSDP.Value(key)
			if !ok {
				return fmt.Errorf("MSDP variable %q not received", key)
			}
			b, _ := json.MarshalIndent(v, "", "  ")
			s.OutputClient(fmt.Sprintf("MSDP %s:\n%s", key, string(b)))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "theme",
		Description: "List or switch TUI color theme live: #theme [mocha|macchiato|frappe|tokyo|gruvbox|nord|rose-pine|terminal]",
		Handler: func(args string) error {
			name := strings.ToLower(strings.TrimSpace(args))
			if name == "" || name == "list" {
				s.Manager.emitUI(UIEvent{Kind: UIEventThemeChange, Session: s.Name, ThemeName: ""})
				return nil
			}
			s.Manager.emitUI(UIEvent{Kind: UIEventThemeChange, Session: s.Name, ThemeName: name})
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "map",
		Description: "Set map style or zoom: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>",
		Handler: func(args string) error {
			fields := strings.Fields(strings.ToLower(strings.TrimSpace(args)))
			if len(fields) == 0 {
				return fmt.Errorf("usage: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>")
			}
			if fields[0] == "zoom" && len(fields) >= 2 {
				px, err := strconv.Atoi(fields[1])
				if err != nil || px < 12 || px > 64 {
					return fmt.Errorf("zoom must be between 12 and 64 pixels")
				}
				s.SetTileZoom(px)
				s.OutputClient(fmt.Sprintf("# Map pixel-tile zoom set to %dpx.", px))
				return nil
			}
			st := atlas.MapStyle(fields[0])
			switch st {
			case atlas.MapStyleAuto, atlas.MapStyleTiles, atlas.MapStyle5x3, atlas.MapStyle3x3, atlas.MapStyle1x1, atlas.MapStyleWilderness:
				s.SetMapStyle(st)
				s.OutputClient(fmt.Sprintf("# Map style set to %q (press F8 for full-screen big map).", st))
				return nil
			default:
				return fmt.Errorf("usage: #map <auto|tiles|5x3|3x3|1x1|wilderness> | #map zoom <16|24|32|40>")
			}
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "setup",
		Description: "Open interactive Settings & Session Manager UI (also F9)",
		Handler: func(_ string) error {
			s.Manager.OpenSetup()
			return nil
		},
	})
	s.Commands.Register(&automation.Command{
		Name:        "config",
		Description: "Open interactive Settings & Session Manager UI (alias for #setup)",
		Handler: func(_ string) error {
			s.Manager.OpenSetup()
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "save-session",
		Description: "Save current session profile to config.toml: #save-session [account] [character]",
		Handler: func(args string) error {
			if s.Name == "null" || s.Config.Host == "" {
				return fmt.Errorf("connect to a MUD first before saving session")
			}
			sc := s.Config
			fields := strings.Fields(args)
			if len(fields) >= 1 {
				sc.AccountName = fields[0]
			}
			if len(fields) >= 2 {
				sc.CharacterName = fields[1]
			}
			if sc.PasswordEnv == "" {
				sc.PasswordEnv = "MUD_PASSWORD"
			}
			sc.AutoReconnect = true
			s.Config = sc
			if err := s.Manager.Config.SaveSession(s.Name, sc); err != nil {
				return err
			}
			s.OutputClient(fmt.Sprintf("# Saved session %q (%s:%d mud=%s account=%q char=%q) to %s",
				s.Name, sc.Host, sc.Port, sc.MUD, sc.AccountName, sc.CharacterName, s.Manager.Config.FilePath))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "perf",
		Description: "Show client vs MUD latency, queue wait, Lua & TUI render timings: #perf [lua|queues|tui|mud|reset]",
		Handler: func(args string) error {
			sub := strings.ToLower(strings.TrimSpace(args))
			if sub == "reset" || sub == "clear" {
				s.Manager.Perf.Reset(s.Name)
				s.OutputClient(fmt.Sprintf("# [perf] Metrics reset for session %q.", s.Name))
				return nil
			}
			s.OutputClient(s.Manager.Perf.FormatReport(s.Name, sub))
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "update",
		Description: "Check for or install Abacura updates from GitHub Releases: #update [check|install]",
		Handler: func(args string) error {
			sub := strings.ToLower(strings.TrimSpace(args))
			install := sub == "install" || sub == "now" || sub == "apply"
			if sub != "" && sub != "check" && sub != "status" && !install {
				s.OutputClient("# Usage: #update [check|install]")
				return nil
			}
			s.OutputClient(fmt.Sprintf("# [update] Checking GitHub Releases (current: v%s)...", version.Version))
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				c := updater.DefaultClient()
				info, err := c.Check(ctx, version.Version)
				if err != nil {
					s.OutputClient(fmt.Sprintf("# [update] Check failed: %v", err))
					return
				}
				if !info.Available {
					s.OutputClient(fmt.Sprintf("# [update] You are up to date (v%s; latest release: %s).", info.CurrentVersion, info.TagName))
					return
				}
				if !install {
					if info.AssetURL != "" {
						s.OutputClient(fmt.Sprintf("# [update] New version %s available (you have v%s)! Run `#update install` to download & install (%s), or visit %s",
							info.TagName, info.CurrentVersion, info.AssetName, info.HTMLURL))
					} else {
						s.OutputClient(fmt.Sprintf("# [update] New version %s available (you have v%s)! Download at %s",
							info.TagName, info.CurrentVersion, info.HTMLURL))
					}
					return
				}
				exePath, err := c.Apply(ctx, info, func(msg string) {
					s.OutputClient("# [update] " + msg)
				})
				if err != nil {
					s.OutputClient(fmt.Sprintf("# [update] Install failed: %v", err))
					return
				}
				s.OutputClient(fmt.Sprintf("# [update] Updated %s to %s! Restart Abacura to launch the new version.", exePath, info.TagName))
			}()
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "mob",
		Description: "Inspect or update the persistent mob registry: #mob [stats|<name>|room [vnum]|area [name]|search <q>|tag <t>|kw <name>=<kw>|addtag <name>=<t>|deltag <name>=<t>|note <name>=<txt>|del <name>]",
		Handler: func(args string) error {
			reg := s.bestiary
			if reg == nil {
				return fmt.Errorf("mob registry unavailable")
			}
			raw := strings.TrimSpace(args)
			if raw == "" || strings.EqualFold(raw, "stats") {
				total, sightings, tags := reg.Stats()
				var tagParts []string
				for t, c := range tags {
					tagParts = append(tagParts, fmt.Sprintf("%s:%d", t, c))
				}
				sort.Strings(tagParts)
				tagStr := "none"
				if len(tagParts) > 0 {
					tagStr = strings.Join(tagParts, ", ")
				}
				s.OutputClient(fmt.Sprintf("# [mob] Registry (%s): %d mob(s), %d room sighting(s) | Tags: %s", reg.MUD(), total, sightings, tagStr))
				return nil
			}
			sub, rest, _ := strings.Cut(raw, " ")
			lsub := strings.ToLower(strings.TrimSpace(sub))
			rest = strings.TrimSpace(rest)

			formatMobList := func(header string, list []bestiary.Mob) {
				if len(list) == 0 {
					s.OutputClient("# [mob] " + header + ": (none)")
					return
				}
				var sb strings.Builder
				fmt.Fprintf(&sb, "# [mob] %s (%d):", header, len(list))
				for _, m := range list {
					kw := ""
					if len(m.Keywords) > 0 {
						kw = " kw=" + strings.Join(m.Keywords, ",")
					}
					tg := ""
					if len(m.Tags) > 0 {
						tg = " [" + strings.Join(m.Tags, ",") + "]"
					}
					fmt.Fprintf(&sb, "\n  - %s%s%s (kills:%d rooms:%d)", m.Name, kw, tg, m.Kills, len(m.Rooms))
				}
				s.OutputClient(sb.String())
			}

			splitAssign := func(s string) (string, string, bool) {
				if left, right, ok := strings.Cut(s, "="); ok {
					return strings.TrimSpace(left), strings.TrimSpace(right), true
				}
				fields := strings.Fields(s)
				if len(fields) >= 2 {
					return strings.Join(fields[:len(fields)-1], " "), fields[len(fields)-1], true
				}
				return "", "", false
			}

			switch lsub {
			case "room":
				vnum := rest
				if vnum == "" {
					vnum = s.CurrentRoomContext()
				}
				formatMobList("Room ["+vnum+"]", reg.InRoom(vnum))
				return nil
			case "area":
				area := rest
				if area == "" {
					area = s.Vitals().AreaName
				}
				formatMobList("Area '"+area+"'", reg.InArea(area, 40))
				return nil
			case "search":
				formatMobList("Search '"+rest+"'", reg.Search(rest, "", 30))
				return nil
			case "tag":
				formatMobList("Tag '"+rest+"'", reg.Search("", rest, 40))
				return nil
			case "kw", "keyword":
				name, kw, ok := splitAssign(rest)
				if !ok || name == "" || kw == "" {
					return fmt.Errorf("usage: #mob kw <mob name> = <keyword>")
				}
				m, ok := reg.SetKeyword(name, kw)
				if !ok {
					return fmt.Errorf("failed to set keyword for %q", name)
				}
				s.OutputClient(fmt.Sprintf("# [mob] %s -> primary keyword set to %q (all: %s).", m.Name, kw, strings.Join(m.Keywords, ", ")))
				return nil
			case "addtag":
				name, tg, ok := splitAssign(rest)
				if !ok || name == "" || tg == "" {
					return fmt.Errorf("usage: #mob addtag <mob name> = <tag>")
				}
				m, ok := reg.Observe(bestiary.Observation{Name: name, Tags: []string{tg}})
				if !ok {
					return fmt.Errorf("failed to tag %q", name)
				}
				s.OutputClient(fmt.Sprintf("# [mob] %s tags: [%s]", m.Name, strings.Join(m.Tags, ", ")))
				return nil
			case "deltag", "untag":
				name, tg, ok := splitAssign(rest)
				if !ok || name == "" || tg == "" {
					return fmt.Errorf("usage: #mob deltag <mob name> = <tag>")
				}
				m, ok := reg.Observe(bestiary.Observation{Name: name, RemoveTags: []string{tg}})
				if !ok {
					return fmt.Errorf("failed to untag %q", name)
				}
				s.OutputClient(fmt.Sprintf("# [mob] %s tags: [%s]", m.Name, strings.Join(m.Tags, ", ")))
				return nil
			case "note", "notes":
				name, txt, ok := strings.Cut(rest, "=")
				if !ok || strings.TrimSpace(name) == "" {
					return fmt.Errorf("usage: #mob note <mob name> = <notes>")
				}
				noteStr := strings.TrimSpace(txt)
				m, ok := reg.Observe(bestiary.Observation{Name: strings.TrimSpace(name), Notes: &noteStr})
				if !ok {
					return fmt.Errorf("failed to set note for %q", name)
				}
				s.OutputClient(fmt.Sprintf("# [mob] %s note updated.", m.Name))
				return nil
			case "del", "delete":
				if rest == "" {
					return fmt.Errorf("usage: #mob del <mob name>")
				}
				if reg.Delete(rest) {
					s.OutputClient(fmt.Sprintf("# [mob] Deleted %q from %s registry.", rest, reg.MUD()))
				} else {
					s.OutputClient(fmt.Sprintf("# [mob] %q not found.", rest))
				}
				return nil
			}

			// Default: lookup single mob card (exact match first, else search fallback).
			m, ok := reg.Get(raw)
			if !ok {
				matches := reg.Search(raw, "", 15)
				if len(matches) == 1 {
					m = matches[0]
					ok = true
				} else {
					formatMobList("Search '"+raw+"'", matches)
					return nil
				}
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "# [mob] %s (key: %s | mud: %s)", m.Name, m.Key, m.MUD)
			if len(m.Keywords) > 0 {
				fmt.Fprintf(&sb, "\n  Keywords : %s", strings.Join(m.Keywords, ", "))
			}
			if len(m.Tags) > 0 {
				fmt.Fprintf(&sb, "\n  Tags     : %s", strings.Join(m.Tags, ", "))
			}
			fmt.Fprintf(&sb, "\n  Record   : kills=%d, deaths_to=%d, rooms=%d", m.Kills, m.DeathsTo, len(m.Rooms))
			if m.Notes != "" {
				fmt.Fprintf(&sb, "\n  Notes    : %s", m.Notes)
			}
			if len(m.Rooms) > 0 {
				var rlist []bestiary.RoomSighting
				for _, rs := range m.Rooms {
					rlist = append(rlist, rs)
				}
				sort.Slice(rlist, func(i, j int) bool { return rlist[i].SeenCount > rlist[j].SeenCount })
				if len(rlist) > 8 {
					rlist = rlist[:8]
				}
				var rparts []string
				for _, rs := range rlist {
					lbl := fmt.Sprintf("[%s]", rs.RoomVnum)
					if rs.AreaName != "" {
						lbl += " " + rs.AreaName
					}
					if len(rs.Metadata) > 0 {
						if b, err := json.Marshal(rs.Metadata); err == nil {
							lbl += " " + string(b)
						}
					}
					lbl += fmt.Sprintf(" x%d", rs.SeenCount)
					rparts = append(rparts, lbl)
				}
				fmt.Fprintf(&sb, "\n  Rooms    : %s", strings.Join(rparts, "; "))
			}
			if len(m.Metadata) > 0 {
				if b, err := json.Marshal(m.Metadata); err == nil {
					fmt.Fprintf(&sb, "\n  Meta     : %s", string(b))
				}
			}
			s.OutputClient(sb.String())
			return nil
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "quit",
		Description: "Exit Abacura cleanly",
		Handler: func(args string) error {
			s.Manager.emitUI(UIEvent{Kind: UIEventQuit})
			return nil
		},
	})
}
