package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"image"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

type panelCacheEntry struct {
	width    int
	seq      uint64
	text     string
	fetching bool
}

// Client connects to an Abacura daemon over its Unix domain socket and implements
// tui.Backend so the native Bubble Tea v2 TUI attaches seamlessly with zero duplicate UI code.
type Client struct {
	socketPath string
	conn       net.Conn
	writeMu    sync.Mutex
	bw         *bufio.Writer

	nextID    atomic.Uint64
	pendingMu sync.Mutex
	pending   map[uint64]chan Envelope

	onEventMu sync.RWMutex
	onEvent   func(engine.UIEvent)

	// Local read-optimized mirror hydrated on Attach and updated on every pushed WireEvent,
	// keeping AppModel.View() fast and allocation-light over the Unix socket.
	stateMu      sync.RWMutex
	cfg          *config.Config
	perfTUI      *perf.TUIMetrics
	order        []string
	active       string
	aiProviders  []string
	layout       string
	snapshots        map[string]tui.SessionSnapshot
	worldVers        map[string]uint64
	roomCounts       map[string]int
	worldKnown       map[string]bool
	unread           map[string]int
	autonomy         map[string]string
	stateSeq         map[string]uint64
	leftPanels       map[string]panelCacheEntry
	rightPanels      map[string]panelCacheEntry
	lastPerfResetGen uint64
	perfResetInit    bool

	closeOnce sync.Once
	closedCh  chan struct{}
}

// Ensure *Client satisfies tui.Backend at compile time.
var _ tui.Backend = (*Client)(nil)

// Dial connects to the Abacura daemon at socketPath (defaults to DefaultSocketPath).
func Dial(socketPath string) (*Client, error) {
	if socketPath == "" {
		socketPath = DefaultSocketPath()
	}
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect to abacura daemon at %s: %w", socketPath, err)
	}
	c := &Client{
		socketPath:  socketPath,
		conn:        conn,
		bw:          bufio.NewWriterSize(conn, 32*1024),
		pending:     make(map[uint64]chan Envelope),
		perfTUI:     perf.NewCollector().TUI(),
		snapshots:   make(map[string]tui.SessionSnapshot),
		worldVers:   make(map[string]uint64),
		roomCounts:  make(map[string]int),
		worldKnown:  make(map[string]bool),
		unread:      make(map[string]int),
		autonomy:    make(map[string]string),
		stateSeq:    make(map[string]uint64),
		leftPanels:  make(map[string]panelCacheEntry),
		rightPanels: make(map[string]panelCacheEntry),
		closedCh:    make(chan struct{}),
	}
	go c.readLoop()
	go c.tuiPerfReporter()
	return c, nil
}

// SetEventHandler registers the callback receiving live engine.UIEvent updates from the daemon.
func (c *Client) SetEventHandler(fn func(engine.UIEvent)) {
	c.onEventMu.Lock()
	c.onEvent = fn
	c.onEventMu.Unlock()
}

// Attach hydrates local state (config, sessions, scrollback, comms, vitals, layout) from the daemon.
func (c *Client) Attach() (*AttachSnapshot, error) {
	var snap AttachSnapshot
	if err := c.call("attach_snapshot", nil, &snap); err != nil {
		return nil, err
	}
	c.stateMu.Lock()
	if snap.Config != nil {
		c.cfg = snap.Config.Clone()
	} else {
		c.cfg = config.DefaultConfig()
	}
	c.active = snap.ActiveSession
	c.order = append([]string(nil), snap.SessionNames...)
	c.aiProviders = append([]string(nil), snap.AIProviders...)
	c.layout = snap.Layout
	c.lastPerfResetGen = snap.PerfResetGen
	c.perfResetInit = true
	for name, sn := range snap.Sessions {
		c.snapshots[name] = sn
		c.worldVers[name] = sn.WorldVer
		c.roomCounts[name] = sn.RoomCount
		c.worldKnown[name] = true
		c.unread[name] = sn.Unread
		c.autonomy[name] = sn.Autonomy
		c.stateSeq[name]++
	}
	c.stateMu.Unlock()
	return &snap, nil
}

// Status queries the daemon's runtime status (`abacura status`).
func (c *Client) Status() (DaemonStatus, error) {
	var st DaemonStatus
	err := c.call("status", nil, &st)
	return st, err
}

// RequestShutdown asks the daemon to shut down cleanly (`abacura stop`).
func (c *Client) RequestShutdown() error {
	return c.call("shutdown", nil, nil)
}

// Closed returns a channel that closes when the daemon connection terminates.
func (c *Client) Closed() <-chan struct{} { return c.closedCh }

// Close cleanly detaches from the daemon without stopping any MUD sessions.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		close(c.closedCh)
		_ = c.conn.Close()
		c.pendingMu.Lock()
		for id, ch := range c.pending {
			delete(c.pending, id)
			close(ch)
		}
		c.pendingMu.Unlock()
	})
	return nil
}

func (c *Client) readLoop() {
	defer func() { _ = c.Close() }()
	scanner := bufio.NewScanner(c.conn)
	scanner.Buffer(make([]byte, 64*1024), maxFrameBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var env Envelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		switch env.Type {
		case "resp":
			c.pendingMu.Lock()
			ch, ok := c.pending[env.ID]
			if ok {
				delete(c.pending, env.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				ch <- env
			}
		case "event":
			if env.Event != nil {
				c.applyWireEvent(env.Event)
				c.onEventMu.RLock()
				cb := c.onEvent
				c.onEventMu.RUnlock()
				if cb != nil {
					cb(env.Event.UIEvent)
				}
			}
		}
	}
}

func (c *Client) applyWireEvent(we *WireEvent) {
	ev := we.UIEvent
	c.stateMu.Lock()
	if ev.Session != "" {
		c.worldKnown[ev.Session] = true
		if we.WorldVer > 0 {
			c.worldVers[ev.Session] = we.WorldVer
		}
		if we.RoomCount > 0 {
			c.roomCounts[ev.Session] = we.RoomCount
		}
	}
	switch ev.Kind {
	case engine.UIEventSessionCreated:
		found := false
		for _, n := range c.order {
			if n == ev.Session {
				found = true
				break
			}
		}
		if !found && ev.Session != "" {
			c.order = append(c.order, ev.Session)
		}
		c.stateSeq[ev.Session]++
	case engine.UIEventSessionSwitch:
		if ev.Session != "" {
			c.active = ev.Session
			c.unread[ev.Session] = 0
		}
	case engine.UIEventStateChange:
		c.stateSeq[ev.Session]++
	case engine.UIEventPasswordMode:
		if sn, ok := c.snapshots[ev.Session]; ok {
			sn.PasswordOn = ev.PasswordOn
			c.snapshots[ev.Session] = sn
		}
	case engine.UIEventLine:
		if ev.Session != "" && ev.Session != c.active {
			c.unread[ev.Session]++
		}
	}
	c.stateMu.Unlock()
}

func (c *Client) call(method string, params any, out any) error {
	id := c.nextID.Add(1)
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	ch := make(chan Envelope, 1)
	c.pendingMu.Lock()
	select {
	case <-c.closedCh:
		c.pendingMu.Unlock()
		return fmt.Errorf("daemon connection closed")
	default:
		c.pending[id] = ch
	}
	c.pendingMu.Unlock()

	env := Envelope{Type: "req", ID: id, Method: method, Params: rawParams}
	b, err := json.Marshal(env)
	if err != nil {
		c.removePending(id)
		return err
	}
	b = append(b, '\n')

	c.writeMu.Lock()
	_, werr := c.bw.Write(b)
	if werr == nil {
		werr = c.bw.Flush()
	}
	c.writeMu.Unlock()
	if werr != nil {
		c.removePending(id)
		return werr
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return fmt.Errorf("daemon disconnected")
		}
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-c.closedCh:
		c.removePending(id)
		return fmt.Errorf("daemon disconnected")
	case <-time.After(5 * time.Second):
		c.removePending(id)
		return fmt.Errorf("daemon RPC %q timed out", method)
	}
}

func (c *Client) removePending(id uint64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

// --- tui.Backend implementation ---

func (c *Client) IsRemote() bool          { return true }
func (c *Client) PerfTUI() *perf.TUIMetrics { return c.perfTUI }

func (c *Client) Config() *config.Config {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.cfg == nil {
		return config.DefaultConfig()
	}
	return c.cfg
}

func (c *Client) SessionNames() []string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	out := make([]string, len(c.order))
	copy(out, c.order)
	return out
}

func (c *Client) ActiveSession() string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.active
}

func (c *Client) SetActive(name string) bool {
	c.stateMu.Lock()
	c.active = name
	c.unread[name] = 0
	c.stateMu.Unlock()
	var res map[string]bool
	if err := c.call("set_active", sessionParam{Session: name}, &res); err != nil {
		return false
	}
	return res["ok"]
}

func (c *Client) SessionSnapshot(name string) (tui.SessionSnapshot, bool) {
	c.stateMu.RLock()
	if sn, ok := c.snapshots[name]; ok {
		c.stateMu.RUnlock()
		return sn, true
	}
	c.stateMu.RUnlock()

	var sn tui.SessionSnapshot
	if err := c.call("session_snapshot", sessionParam{Session: name}, &sn); err != nil {
		return tui.SessionSnapshot{}, false
	}
	c.stateMu.Lock()
	c.snapshots[name] = sn
	c.worldVers[name] = sn.WorldVer
	c.roomCounts[name] = sn.RoomCount
	c.worldKnown[name] = true
	c.autonomy[name] = sn.Autonomy
	c.stateMu.Unlock()
	return sn, true
}

func (c *Client) SessionUnread(name string) int {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.unread[name]
}

func (c *Client) SessionAutonomy(name string) string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if a := c.autonomy[name]; a != "" {
		return a
	}
	return string(config.AutonomyReadOnly)
}

func (c *Client) HandleInput(session, line string) {
	_ = c.call("handle_input", inputParam{Session: session, Line: line}, nil)
}

func (c *Client) OutputClient(session, text string) {
	_ = c.call("output_client", inputParam{Session: session, Line: text}, nil)
}

func (c *Client) CompleteInput(session, prefix string) []string {
	var matches []string
	_ = c.call("complete_input", completeParam{Session: session, Prefix: prefix}, &matches)
	return matches
}

func (c *Client) Connect(name, host string, port int, useTLS bool) error {
	return c.call("connect", connectParam{Name: name, Host: host, Port: port, UseTLS: useTLS}, nil)
}

func (c *Client) Resize(width, height uint16) {
	_ = c.call("resize", resizeParam{Width: width, Height: height}, nil)
}

func (c *Client) LoadLayout() string {
	c.stateMu.RLock()
	l := c.layout
	c.stateMu.RUnlock()
	if l != "" {
		return l
	}
	var res map[string]string
	_ = c.call("load_layout", nil, &res)
	return res["layout"]
}

func (c *Client) SaveLayout(layoutJSON string) {
	c.stateMu.Lock()
	c.layout = layoutJSON
	c.stateMu.Unlock()
	_ = c.call("save_layout", map[string]string{"layout": layoutJSON}, nil)
}

func (c *Client) ReloadAI() {
	var res struct {
		Providers []string `json:"providers"`
	}
	if err := c.call("reload_ai", nil, &res); err == nil {
		c.stateMu.Lock()
		c.aiProviders = res.Providers
		c.stateMu.Unlock()
	}
}

func (c *Client) KillAI() {
	_ = c.call("kill_ai", nil, nil)
}

func (c *Client) ApproveAI(id string) error {
	return c.call("approve_ai", map[string]string{"id": id}, nil)
}

func (c *Client) DenyAI(id string) {
	_ = c.call("deny_ai", map[string]string{"id": id}, nil)
}

func (c *Client) AIProviders() []string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	out := make([]string, len(c.aiProviders))
	copy(out, c.aiProviders)
	return out
}

func (c *Client) ConfigureAutonomy(session string, mode config.AutonomyMode, rate float64, blocked []string) {
	c.stateMu.Lock()
	c.autonomy[session] = string(mode)
	c.stateMu.Unlock()
	_ = c.call("configure_autonomy", autonomyParam{Session: session, Mode: mode, Rate: rate, Blocked: blocked}, nil)
}

// ReportTUIPerf pushes the local TUI rendering metrics snapshot to the daemon and
// resets the local histograms if the daemon's perf counters were reset since last report.
func (c *Client) ReportTUIPerf() error {
	if c.perfTUI == nil {
		return nil
	}
	c.stateMu.RLock()
	gen := c.lastPerfResetGen
	c.stateMu.RUnlock()

	snap := c.perfTUI.Snapshot()
	var res reportTUIPerfResult
	if err := c.call("report_tui_perf", reportTUIPerfParam{ResetGen: gen, Snapshot: snap}, &res); err != nil {
		return err
	}
	c.stateMu.Lock()
	if !c.perfResetInit {
		c.perfResetInit = true
		c.lastPerfResetGen = res.ResetGen
	} else if res.ResetGen != c.lastPerfResetGen {
		c.lastPerfResetGen = res.ResetGen
		c.perfTUI.Reset()
	}
	c.stateMu.Unlock()
	return nil
}

func (c *Client) tuiPerfReporter() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var lastCount uint64
	for {
		select {
		case <-c.closedCh:
			return
		case <-ticker.C:
			if c.perfTUI == nil {
				continue
			}
			snap := c.perfTUI.Snapshot()
			cur := snap.ViewRender.Count + snap.MapTileRender.Count + snap.MapTextRender.Count
			if cur == 0 && lastCount == 0 {
				continue
			}
			lastCount = cur
			_ = c.ReportTUIPerf()
		}
	}
}

func (c *Client) RenderLeftPanel(session string, width int) string {
	return c.renderPanelCached(session, width, true)
}

func (c *Client) RenderRightPanel(session string, width int) string {
	return c.renderPanelCached(session, width, false)
}

// renderPanelCached is 100% non-blocking so AppModel.View() never performs a synchronous
// Unix-socket RPC on the Bubble Tea render thread. Stale entries trigger a single coalesced
// background refresh that emits UIEventPanelsUpdated only if the rendered text changed.
func (c *Client) renderPanelCached(session string, width int, isLeft bool) string {
	c.stateMu.Lock()
	panels := c.rightPanels
	if isLeft {
		panels = c.leftPanels
	}
	seq := c.stateSeq[session]
	ent := panels[session]
	text := ent.text
	needFetch := (ent.width != width || ent.seq != seq || (ent.seq == 0 && seq == 0 && ent.width == 0)) && !ent.fetching
	if needFetch {
		ent.fetching = true
		panels[session] = ent
	}
	c.stateMu.Unlock()

	if needFetch {
		go c.fetchPanelAsync(session, width, seq, isLeft)
	}
	return text
}

func (c *Client) fetchPanelAsync(session string, width int, reqSeq uint64, isLeft bool) {
	method := "render_right_panel"
	if isLeft {
		method = "render_left_panel"
	}
	for {
		var res map[string]string
		err := c.call(method, panelParam{Session: session, Width: width}, &res)

		c.stateMu.Lock()
		panels := c.rightPanels
		if isLeft {
			panels = c.leftPanels
		}
		if err != nil {
			ent := panels[session]
			ent.fetching = false
			panels[session] = ent
			c.stateMu.Unlock()
			return
		}
		txt := res["text"]
		prev := panels[session].text
		curSeq := c.stateSeq[session]
		changed := txt != prev
		if curSeq != reqSeq {
			// Another state change arrived while this RPC was in flight; store latest text
			// and loop once more to converge without spawning extra goroutines.
			panels[session] = panelCacheEntry{width: width, seq: reqSeq, text: txt, fetching: true}
			reqSeq = curSeq
			c.stateMu.Unlock()
			if changed {
				c.emitSyntheticEvent(engine.UIEvent{Kind: engine.UIEventPanelsUpdated, Session: session})
			}
			continue
		}
		panels[session] = panelCacheEntry{width: width, seq: reqSeq, text: txt, fetching: false}
		c.stateMu.Unlock()

		if changed {
			c.emitSyntheticEvent(engine.UIEvent{Kind: engine.UIEventPanelsUpdated, Session: session})
		}
		return
	}
}

func (c *Client) emitSyntheticEvent(ev engine.UIEvent) {
	c.onEventMu.RLock()
	cb := c.onEvent
	c.onEventMu.RUnlock()
	if cb != nil {
		cb(ev)
	}
}

func (c *Client) RenderMapText(session, vnum string, w, h int, style atlas.MapStyle, wild bool) string {
	var res map[string]string
	if err := c.call("render_map_text", mapTextParam{Session: session, Vnum: vnum, W: w, H: h, Style: style, Wild: wild}, &res); err != nil {
		return ""
	}
	return res["text"]
}

func (c *Client) RenderMapTile(session, vnum string, w, h, tileZoom int) *image.RGBA {
	var res map[string]string
	if err := c.call("render_map_tile", mapTileParam{Session: session, Vnum: vnum, W: w, H: h, TileZoom: tileZoom}, &res); err != nil {
		return nil
	}
	img, err := decodeRGBA(res["png_b64"])
	if err != nil {
		return nil
	}
	return img
}

func (c *Client) RoomAtCell(session, centerVnum string, w, h, col, row int, style atlas.MapStyle, tileZoom int, wild bool) (atlas.Room, bool) {
	var res roomAtCellResult
	if err := c.call("room_at_cell", roomAtCellParam{
		Session: session, CenterVnum: centerVnum, W: w, H: h, Col: col, Row: row,
		Style: style, TileZoom: tileZoom, Wild: wild,
	}, &res); err != nil {
		return atlas.Room{}, false
	}
	return res.Room, res.Found
}

func (c *Client) FindPath(session, fromVnum, toVnum string, charLevel int) (*atlas.TravelPath, bool) {
	var res findPathResult
	if err := c.call("find_path", findPathParam{
		Session: session, FromVnum: fromVnum, ToVnum: toVnum, CharLevel: charLevel,
	}, &res); err != nil {
		return nil, false
	}
	return res.Path, res.Found
}

func (c *Client) WorldVersion(session string) (uint64, int) {
	c.stateMu.RLock()
	ver := c.worldVers[session]
	cnt := c.roomCounts[session]
	known := c.worldKnown[session]
	c.stateMu.RUnlock()
	if known || ver > 0 || cnt > 0 {
		return ver, cnt
	}
	var res worldVersionResult
	if err := c.call("world_version", sessionParam{Session: session}, &res); err != nil {
		return 0, 0
	}
	c.stateMu.Lock()
	c.worldVers[session] = res.Version
	c.roomCounts[session] = res.RoomCount
	c.worldKnown[session] = true
	c.stateMu.Unlock()
	return res.Version, res.RoomCount
}

func (c *Client) ImportLegacyWorld(worldPath, locsPath, mudName string) (string, error) {
	var res map[string]string
	if err := c.call("import_world", importWorldParam{WorldPath: worldPath, LocsPath: locsPath, MUDName: mudName}, &res); err != nil {
		return "", err
	}
	return res["note"], nil
}
