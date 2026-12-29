package mud

import (
	"encoding/json"
	"sync"

	glua "github.com/yuin/gopher-lua"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
)

// GenericVitals holds normalized character vitals that any MUD adapter can populate
// for generic status bars, multi-session tab badges, and AI context.
type GenericVitals struct {
	Name        string
	Class       string
	Level       int
	HP          int
	HPMax       int
	MP          int
	MPMax       int
	SP          int
	SPMax       int
	XP          int64
	XPTNL       int64
	Gold        int64
	RoomName    string
	RoomVnum    string
	AreaName    string
	InCombat    bool
	Opponent    string
	OpponentPct int
	Wilderness  bool
	Extra       map[string]string
}

// SessionAPI exposes safe session hooks to a pluggable MUD adapter without import cycles.
type SessionAPI interface {
	SessionName() string
	SessionConfig() config.SessionConfig
	World() *atlas.World
	OutputClient(text string)
	HandleInput(line string)
	SendRawCommand(cmd string)
	SendSecret(secret string)
	EnqueueTask(t automation.Task) uint64
	FlushQueue(queueName string) int
	RegisterCommand(cmd *automation.Command)
	AddTrigger(t *automation.Trigger) (string, error)
	AddTicker(t *automation.Ticker) string
	SendGMCP(pkg string, payload any) error
	AppendComms(raw, stripped string, silent bool)
	DispatchEvent(eventType string, data any)
	SetMapStyle(style atlas.MapStyle)
	SetTileZoom(px int)
}

// Adapter is the pluggable MUD-specific extension boundary.
// Core engine packages never depend on any specific MUD implementation.
type Adapter interface {
	Name() string
	OnGMCP(pkg string, raw json.RawMessage, decoded any)
	OnMSDP(variable string, value any)
	OnLine(raw, stripped string)
	OnPrompt(raw, stripped string)
	Vitals() GenericVitals
}

// WorldConfigurer is an optional interface implemented by MUD adapters that attach
// custom dynamic exits (e.g., Wilderness grid) or A* heuristics to the shared World.
type WorldConfigurer interface {
	ConfigureWorld(w *atlas.World)
}

// Initializable is an optional interface implemented by MUD adapters that register
// MUD-specific commands, triggers, or hooks when bound to a session.
type Initializable interface {
	InitSession(api SessionAPI)
}

// PanelRenderer is an optional interface implemented by MUD adapters that provide
// custom sidebar panels (e.g., Kallisti Character/Affects/Group/Combat/Odometer).
type PanelRenderer interface {
	RenderLeftPanel(width int) string
	RenderRightPanel(width int) string
}

// LuaExtender is an optional interface implemented by MUD adapters that register
// MUD-specific globals (e.g., Kallisti `room` and `odometer`) into a session's Lua VM.
type LuaExtender interface {
	RegisterLua(L *glua.LState)
}

// GMCPItemsObserver is an optional interface implemented by MUD adapters that want
// notifications whenever GMCP Char.Items deltas are merged for a location (e.g. "worn").
type GMCPItemsObserver interface {
	OnGMCPItems(location string, items []map[string]any)
}

// ConnectionObserver is an optional interface implemented by MUD adapters that want
// notifications when the underlying network connection drops so login/menu state resets cleanly.
type ConnectionObserver interface {
	OnDisconnect()
}

// CommandObserver is an optional interface implemented by MUD adapters that want
// notifications whenever a non-password command is sent to the MUD (e.g., to auto-learn
// portal / custom traversal exits such as `enter portal` in Atlas).
type CommandObserver interface {
	OnCommandSent(cmd string)
}

// Factory constructs a fresh Adapter instance for a session.
type Factory func() Adapter

var (
	regMu    sync.RWMutex
	registry = make(map[string]Factory)
)

// Register registers a MUD adapter factory by name (e.g., "generic", "kallisti").
func Register(name string, factory Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[name] = factory
}

// Create instantiates the named MUD adapter, falling back to "generic" if unknown.
func Create(name string) Adapter {
	regMu.RLock()
	defer regMu.RUnlock()
	if f, ok := registry[name]; ok {
		return f()
	}
	if f, ok := registry["generic"]; ok {
		return f()
	}
	return nil
}
