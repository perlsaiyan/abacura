package tui

import (
	"fmt"
	"image"
	"strings"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/migrate"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

// SessionSnapshot captures the full initial state of one session for TUI hydration
// (used identically by standalone LocalBackend and remote daemon.Client attach).
type SessionSnapshot struct {
	Name       string                  `json:"name"`
	Connected  bool                    `json:"connected"`
	Vitals     mud.GenericVitals       `json:"vitals"`
	Queue      automation.TaskSnapshot `json:"queue"`
	MapStyle   atlas.MapStyle          `json:"map_style"`
	Unread     int                     `json:"unread"`
	Scrollback []engine.OutputLine     `json:"scrollback"`
	Comms      []engine.OutputLine     `json:"comms"`
	AIEntries  []ai.CopilotEntry       `json:"ai_entries"`
	Autonomy   string                  `json:"autonomy"`
	WorldVer   uint64                  `json:"world_ver"`
	RoomCount  int                     `json:"room_count"`
}

// Backend abstracts the engine behind AppModel and SettingsModal so both standalone mode
// (LocalBackend wrapping *engine.Manager) and client-server attach mode (daemon.Client over
// a Unix domain socket) share 100% of the Bubble Tea v2 TUI code.
type Backend interface {
	IsRemote() bool
	Config() *config.Config
	PerfTUI() *perf.TUIMetrics

	SessionNames() []string
	ActiveSession() string
	SetActive(name string) bool
	SessionSnapshot(name string) (SessionSnapshot, bool)
	SessionUnread(name string) int
	SessionAutonomy(name string) string

	HandleInput(session, line string)
	OutputClient(session, text string)
	CompleteInput(session, prefix string) []string
	Connect(name, host string, port int, useTLS bool) error
	Resize(width, height uint16)

	LoadLayout() string
	SaveLayout(layoutJSON string)

	ReloadAI()
	KillAI()
	ApproveAI(id string) error
	DenyAI(id string)
	AIProviders() []string
	ConfigureAutonomy(session string, mode config.AutonomyMode, rate float64, blocked []string)

	RenderLeftPanel(session string, width int) string
	RenderRightPanel(session string, width int) string
	RenderMapText(session, vnum string, w, h int, style atlas.MapStyle, wild bool) string
	RenderMapTile(session, vnum string, w, h, tileZoom int) *image.RGBA
	RoomAtCell(session, centerVnum string, w, h, col, row int, style atlas.MapStyle, tileZoom int, wild bool) (atlas.Room, bool)
	FindPath(session, fromVnum, toVnum string, charLevel int) (*atlas.TravelPath, bool)
	WorldVersion(session string) (version uint64, roomCount int)

	ImportLegacyWorld(worldPath, locsPath, mudName string) (string, error)
}

// LocalBackend adapts an in-process *engine.Manager to tui.Backend for standalone mode.
type LocalBackend struct {
	mgr *engine.Manager
}

// NewLocalBackend wraps an in-process engine.Manager as a tui.Backend.
func NewLocalBackend(mgr *engine.Manager) *LocalBackend {
	return &LocalBackend{mgr: mgr}
}

func (b *LocalBackend) IsRemote() bool          { return false }
func (b *LocalBackend) Config() *config.Config  { return b.mgr.Config }
func (b *LocalBackend) PerfTUI() *perf.TUIMetrics {
	if b.mgr == nil || b.mgr.Perf == nil {
		return nil
	}
	return b.mgr.Perf.TUI()
}

func (b *LocalBackend) SessionNames() []string { return b.mgr.SessionNames() }

func (b *LocalBackend) ActiveSession() string {
	if s := b.mgr.Active(); s != nil {
		return s.Name
	}
	return "null"
}

func (b *LocalBackend) SetActive(name string) bool { return b.mgr.SetActive(name) }

func (b *LocalBackend) SessionSnapshot(name string) (SessionSnapshot, bool) {
	ses, ok := b.mgr.Session(name)
	if !ok {
		return SessionSnapshot{}, false
	}
	snap := SessionSnapshot{
		Name:       ses.Name,
		Connected:  ses.IsConnected(),
		Vitals:     ses.Vitals(),
		Queue:      ses.Queue.Snapshot(),
		MapStyle:   ses.MapStyle(),
		Unread:     ses.UnreadCount(),
		Scrollback: ses.ScrollbackSnapshot(),
		Comms:      ses.CommsSnapshot(),
		Autonomy:   b.SessionAutonomy(name),
	}
	if b.mgr.AI != nil {
		snap.AIEntries = b.mgr.AI.DrawerEntries(name)
	}
	if w := ses.World(); w != nil {
		snap.WorldVer = w.Version()
		snap.RoomCount = w.RoomCount()
	}
	return snap, true
}

func (b *LocalBackend) SessionUnread(name string) int {
	if ses, ok := b.mgr.Session(name); ok {
		return ses.UnreadCount()
	}
	return 0
}

func (b *LocalBackend) SessionAutonomy(name string) string {
	if b.mgr.AI != nil {
		return string(b.mgr.AI.Guardrails.Mode(name))
	}
	return string(config.AutonomyReadOnly)
}

func (b *LocalBackend) HandleInput(session, line string) {
	if ses, ok := b.mgr.Session(session); ok {
		ses.HandleInput(line)
	}
}

func (b *LocalBackend) OutputClient(session, text string) {
	if ses, ok := b.mgr.Session(session); ok {
		ses.OutputClient(text)
	}
}

func (b *LocalBackend) CompleteInput(session, prefix string) []string {
	if ses, ok := b.mgr.Session(session); ok {
		return ses.CompleteInput(prefix)
	}
	return nil
}

func (b *LocalBackend) Connect(name, host string, port int, useTLS bool) error {
	_, err := b.mgr.Connect(name, host, port, useTLS)
	return err
}

func (b *LocalBackend) Resize(width, height uint16) { b.mgr.Resize(width, height) }
func (b *LocalBackend) LoadLayout() string          { return b.mgr.LoadLayout() }
func (b *LocalBackend) SaveLayout(layoutJSON string) { b.mgr.SaveLayout(layoutJSON) }
func (b *LocalBackend) ReloadAI()                   { b.mgr.ReloadAI() }
func (b *LocalBackend) KillAI()                     { b.mgr.KillAI() }

func (b *LocalBackend) ApproveAI(id string) error {
	if b.mgr.AI == nil {
		return nil
	}
	_, err := b.mgr.AI.Guardrails.Approve(id)
	return err
}

func (b *LocalBackend) DenyAI(id string) {
	if b.mgr.AI != nil {
		b.mgr.AI.Guardrails.Deny(id)
	}
}

func (b *LocalBackend) AIProviders() []string {
	if b.mgr.AI == nil {
		return nil
	}
	return b.mgr.AI.Router.ProviderNames()
}

func (b *LocalBackend) ConfigureAutonomy(session string, mode config.AutonomyMode, rate float64, blocked []string) {
	if b.mgr.AI != nil {
		b.mgr.AI.Guardrails.ConfigureSession(session, mode, rate, blocked)
	}
}

func (b *LocalBackend) RenderLeftPanel(session string, width int) string {
	ses, ok := b.mgr.Session(session)
	if !ok {
		return ""
	}
	if pr, ok := ses.Adapter.(mud.PanelRenderer); ok {
		return pr.RenderLeftPanel(width)
	}
	return ""
}

func (b *LocalBackend) RenderRightPanel(session string, width int) string {
	ses, ok := b.mgr.Session(session)
	if !ok {
		return ""
	}
	if pr, ok := ses.Adapter.(mud.PanelRenderer); ok {
		return pr.RenderRightPanel(width)
	}
	return ""
}

func (b *LocalBackend) RenderMapText(session, vnum string, w, h int, style atlas.MapStyle, wild bool) string {
	ses, ok := b.mgr.Session(session)
	if !ok || ses.World() == nil {
		return ""
	}
	return ses.World().RenderMap(vnum, w, h, style, wild)
}

func (b *LocalBackend) RenderMapTile(session, vnum string, w, h, tileZoom int) *image.RGBA {
	ses, ok := b.mgr.Session(session)
	if !ok || ses.World() == nil {
		return nil
	}
	return ses.World().RenderTileImage(vnum, w, h, tileZoom)
}

func (b *LocalBackend) RoomAtCell(session, centerVnum string, w, h, col, row int, style atlas.MapStyle, tileZoom int, wild bool) (atlas.Room, bool) {
	ses, ok := b.mgr.Session(session)
	if !ok || ses.World() == nil {
		return atlas.Room{}, false
	}
	return ses.World().RoomAtCell(centerVnum, w, h, col, row, style, tileZoom, wild)
}

func (b *LocalBackend) FindPath(session, fromVnum, toVnum string, charLevel int) (*atlas.TravelPath, bool) {
	ses, ok := b.mgr.Session(session)
	if !ok || ses.World() == nil {
		return nil, false
	}
	return ses.World().FindPath(fromVnum, toVnum, atlas.PathOptions{CharLevel: charLevel})
}

func (b *LocalBackend) WorldVersion(session string) (uint64, int) {
	ses, ok := b.mgr.Session(session)
	if !ok || ses.World() == nil {
		return 0, 0
	}
	w := ses.World()
	return w.Version(), w.RoomCount()
}

func (b *LocalBackend) ImportLegacyWorld(worldPath, locsPath, mudName string) (string, error) {
	if b.mgr.Store == nil {
		return "", fmt.Errorf("storage not enabled")
	}
	if mudName == "" {
		mudName = "kallisti"
	}
	var notes []string
	if worldPath != "" {
		stats, err := migrate.ImportLegacyWorld(worldPath, b.mgr.Store, mudName)
		if err != nil {
			return "", err
		}
		if w := b.mgr.WorldFor(mudName); w != nil {
			_, _ = w.LoadFromDB()
		}
		notes = append(notes, fmt.Sprintf("imported %d rooms/%d exits", stats.Rooms, stats.Exits))
	}
	if locsPath != "" {
		n, err := migrate.ImportLegacyLocations(locsPath, b.mgr.Store, mudName)
		if err != nil {
			return "", err
		}
		if w := b.mgr.WorldFor(mudName); w != nil {
			_, _ = w.LoadFromDB()
		}
		notes = append(notes, fmt.Sprintf("imported %d locations", n))
	}
	return strings.Join(notes, " · "), nil
}
