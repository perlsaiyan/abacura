package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

// DefaultSocketPath returns ~/.local/share/abacura/abacura.sock.
func DefaultSocketPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "abacura.sock")
	}
	return filepath.Join(home, ".local", "share", "abacura", "abacura.sock")
}

// Envelope is a single NDJSON frame exchanged over the Unix domain socket.
//   - Client -> Daemon: Type == "req", ID > 0, Method, Params
//   - Daemon -> Client: Type == "resp", ID == req.ID, Result / Error
//   - Daemon -> Client: Type == "event", Event (push notification)
type Envelope struct {
	Type   string          `json:"type"`
	ID     uint64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Event  *WireEvent      `json:"event,omitempty"`
}

// WireEvent wraps engine.UIEvent with live atlas metadata so remote TUIs know immediately
// when to re-render cached map tiles.
type WireEvent struct {
	UIEvent   engine.UIEvent `json:"ui_event"`
	WorldVer  uint64         `json:"world_ver,omitempty"`
	RoomCount int            `json:"room_count,omitempty"`
}

// SessionStatus is a summary row returned by the `status` RPC (`abacura status`).
type SessionStatus struct {
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	HP        int    `json:"hp"`
	HPMax     int    `json:"hp_max"`
	MP        int    `json:"mp"`
	MPMax     int    `json:"mp_max"`
	RoomVnum  string `json:"room_vnum"`
	RoomName  string `json:"room_name"`
	AreaName  string `json:"area_name"`
	InCombat  bool   `json:"in_combat"`
	Autonomy  string `json:"autonomy"`
}

// DaemonStatus is returned by the `status` RPC.
type DaemonStatus struct {
	PID             int             `json:"pid"`
	Version         string          `json:"version"`
	UptimeSec       float64         `json:"uptime_sec"`
	SocketPath      string          `json:"socket_path"`
	MCPURL          string          `json:"mcp_url,omitempty"`
	AttachedClients int             `json:"attached_clients"`
	Sessions        []SessionStatus `json:"sessions"`
}

// AttachSnapshot hydrates a newly attached TUI client in a single round-trip.
type AttachSnapshot struct {
	Config        *config.Config                 `json:"config"`
	ActiveSession string                         `json:"active_session"`
	SessionNames  []string                       `json:"session_names"`
	AIProviders   []string                       `json:"ai_providers"`
	Layout        string                         `json:"layout"`
	PerfResetGen  uint64                         `json:"perf_reset_gen,omitempty"`
	Sessions      map[string]tui.SessionSnapshot `json:"sessions"`
}

type sessionParam struct {
	Session string `json:"session"`
}

type inputParam struct {
	Session string `json:"session"`
	Line    string `json:"line"`
}

type completeParam struct {
	Session string `json:"session"`
	Prefix  string `json:"prefix"`
}

type connectParam struct {
	Name   string `json:"name"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	UseTLS bool   `json:"use_tls"`
}

type resizeParam struct {
	Width  uint16 `json:"width"`
	Height uint16 `json:"height"`
}

type panelParam struct {
	Session string `json:"session"`
	Width   int    `json:"width"`
}

type mapTextParam struct {
	Session string         `json:"session"`
	Vnum    string         `json:"vnum"`
	W       int            `json:"w"`
	H       int            `json:"h"`
	Style   atlas.MapStyle `json:"style"`
	Wild    bool           `json:"wild"`
}

type mapTileParam struct {
	Session  string `json:"session"`
	Vnum     string `json:"vnum"`
	W        int    `json:"w"`
	H        int    `json:"h"`
	TileZoom int    `json:"tile_zoom"`
}

type roomAtCellParam struct {
	Session    string         `json:"session"`
	CenterVnum string         `json:"center_vnum"`
	W          int            `json:"w"`
	H          int            `json:"h"`
	Col        int            `json:"col"`
	Row        int            `json:"row"`
	Style      atlas.MapStyle `json:"style"`
	TileZoom   int            `json:"tile_zoom"`
	Wild       bool           `json:"wild"`
}

type roomAtCellResult struct {
	Found bool       `json:"found"`
	Room  atlas.Room `json:"room"`
}

type findPathParam struct {
	Session   string `json:"session"`
	FromVnum  string `json:"from_vnum"`
	ToVnum    string `json:"to_vnum"`
	CharLevel int    `json:"char_level"`
}

type findPathResult struct {
	Found bool              `json:"found"`
	Path  *atlas.TravelPath `json:"path,omitempty"`
}

type worldVersionResult struct {
	Version   uint64 `json:"version"`
	RoomCount int    `json:"room_count"`
}

type autonomyParam struct {
	Session string              `json:"session"`
	Mode    config.AutonomyMode `json:"mode"`
	Rate    float64             `json:"rate"`
	Blocked []string            `json:"blocked"`
}

type importWorldParam struct {
	WorldPath string `json:"world_path"`
	LocsPath  string `json:"locs_path"`
	MUDName   string `json:"mud_name"`
}

type reportTUIPerfParam struct {
	ResetGen uint64           `json:"reset_gen"`
	Snapshot perf.TUISnapshot `json:"snapshot"`
}

type reportTUIPerfResult struct {
	ResetGen uint64 `json:"reset_gen"`
}

func encodeRGBA(img *image.RGBA) (string, error) {
	if img == nil {
		return "", nil
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func decodeRGBA(b64 string) (*image.RGBA, error) {
	if b64 == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba, nil
	}
	bounds := img.Bounds()
	rgba := image.NewRGBA(bounds)
	draw.Draw(rgba, bounds, img, bounds.Min, draw.Src)
	return rgba, nil
}
