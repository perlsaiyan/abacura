package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

const maxFrameBytes = 8 * 1024 * 1024 // 8 MiB max NDJSON line (handles large scrollback/PNG frames)

type clientConn struct {
	conn    net.Conn
	sendCh  chan Envelope
	closeCh chan struct{}
	once    sync.Once
}

func (cc *clientConn) enqueue(env Envelope) bool {
	select {
	case <-cc.closeCh:
		return false
	case cc.sendCh <- env:
		return true
	default:
		// Never block the engine on a stalled/paused terminal frontend.
		return false
	}
}

func (cc *clientConn) close() {
	cc.once.Do(func() {
		close(cc.closeCh)
		_ = cc.conn.Close()
	})
}

// Server hosts an engine.Manager over a local Unix domain socket so multiple TUI
// frontends can attach, detach, and re-attach without interrupting live MUD sessions.
type Server struct {
	mgr        *engine.Manager
	local      *tui.LocalBackend
	socketPath string
	version    string
	mcpURL     string
	startedAt  time.Time

	ln net.Listener

	mu          sync.RWMutex
	clients     map[*clientConn]struct{}
	closed      bool
	shutdownCh  chan struct{}
	shutdownOnce sync.Once
	wg          sync.WaitGroup
}

// NewServer creates a daemon server wrapping mgr at socketPath (defaults to DefaultSocketPath).
func NewServer(mgr *engine.Manager, socketPath, version, mcpURL string) *Server {
	if socketPath == "" {
		socketPath = DefaultSocketPath()
	}
	return &Server{
		mgr:        mgr,
		local:      tui.NewLocalBackend(mgr),
		socketPath: socketPath,
		version:    version,
		mcpURL:     mcpURL,
		startedAt:  time.Now(),
		clients:    make(map[*clientConn]struct{}),
		shutdownCh: make(chan struct{}),
	}
}

// SocketPath returns the active Unix socket path.
func (s *Server) SocketPath() string { return s.socketPath }

// ShutdownChan closes when a remote client requests daemon shutdown (e.g. `abacura stop`).
func (s *Server) ShutdownChan() <-chan struct{} { return s.shutdownCh }

// Start binds the Unix domain socket, wires the engine UI event fan-out, and accepts clients.
func (s *Server) Start() error {
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}

	// Probe existing socket file so we refuse to clobber a live daemon while cleaning stale ones.
	if _, err := os.Stat(s.socketPath); err == nil {
		probe, dialErr := net.DialTimeout("unix", s.socketPath, 300*time.Millisecond)
		if dialErr == nil {
			_ = probe.Close()
			return fmt.Errorf("another abacura daemon is already listening on %s", s.socketPath)
		}
		_ = os.Remove(s.socketPath)
	}

	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", s.socketPath, err)
	}
	_ = os.Chmod(s.socketPath, 0o600)
	s.ln = ln

	s.mgr.SetUISink(func(ev engine.UIEvent) {
		var worldVer uint64
		var roomCnt int
		if ev.Session != "" {
			worldVer, roomCnt = s.local.WorldVersion(ev.Session)
		}
		s.broadcast(Envelope{
			Type: "event",
			Event: &WireEvent{
				UIEvent:   ev,
				WorldVer:  worldVer,
				RoomCount: roomCnt,
			},
		})
	})

	s.wg.Add(1)
	go s.acceptLoop()
	return nil
}

// Close stops accepting clients, closes active client sockets, and removes the socket file.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	clients := make([]*clientConn, 0, len(s.clients))
	for cc := range s.clients {
		clients = append(clients, cc)
	}
	s.mu.Unlock()

	s.shutdownOnce.Do(func() { close(s.shutdownCh) })
	if s.ln != nil {
		_ = s.ln.Close()
	}
	for _, cc := range clients {
		cc.close()
	}
	s.wg.Wait()
	_ = os.Remove(s.socketPath)
	return nil
}

// ClientCount returns the number of currently attached frontend clients.
func (s *Server) ClientCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.clients)
}

func (s *Server) broadcast(env Envelope) {
	s.mu.RLock()
	for cc := range s.clients {
		cc.enqueue(env)
	}
	s.mu.RUnlock()
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.mu.RLock()
			closed := s.closed
			s.mu.RUnlock()
			if closed {
				return
			}
			continue
		}

		cc := &clientConn{
			conn:    conn,
			sendCh:  make(chan Envelope, 1024),
			closeCh: make(chan struct{}),
		}
		s.mu.Lock()
		s.clients[cc] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(2)
		go s.writeLoop(cc)
		go s.readLoop(cc)
	}
}

func (s *Server) writeLoop(cc *clientConn) {
	defer s.wg.Done()
	defer cc.close()
	bw := bufio.NewWriterSize(cc.conn, 32*1024)
	for {
		select {
		case <-cc.closeCh:
			return
		case env := <-cc.sendCh:
			b, err := json.Marshal(env)
			if err != nil {
				continue
			}
			b = append(b, '\n')
			if _, err := bw.Write(b); err != nil {
				return
			}
			// Drain queued envelopes before flushing to coalesce bursts cleanly.
			for n := len(cc.sendCh); n > 0; n-- {
				more := <-cc.sendCh
				mb, err := json.Marshal(more)
				if err != nil {
					continue
				}
				mb = append(mb, '\n')
				if _, err := bw.Write(mb); err != nil {
					return
				}
			}
			if err := bw.Flush(); err != nil {
				return
			}
		}
	}
}

func (s *Server) readLoop(cc *clientConn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.clients, cc)
		s.mu.Unlock()
		cc.close()
	}()

	scanner := bufio.NewScanner(cc.conn)
	scanner.Buffer(make([]byte, 64*1024), maxFrameBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req Envelope
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if req.Type != "req" {
			continue
		}
		resp := s.handleRequest(req)
		if req.ID != 0 {
			resp.Type = "resp"
			resp.ID = req.ID
			select {
			case <-cc.closeCh:
				return
			case cc.sendCh <- resp:
			}
		}
	}
}

func (s *Server) handleRequest(req Envelope) Envelope {
	marshalOK := func(v any) Envelope {
		b, err := json.Marshal(v)
		if err != nil {
			return Envelope{Error: err.Error()}
		}
		return Envelope{Result: b}
	}

	switch req.Method {
	case "ping":
		return marshalOK(map[string]any{"pong": true})

	case "status":
		names := s.local.SessionNames()
		rows := make([]SessionStatus, 0, len(names))
		for _, name := range names {
			snap, ok := s.local.SessionSnapshot(name)
			if !ok {
				continue
			}
			rows = append(rows, SessionStatus{
				Name:      name,
				Connected: snap.Connected,
				HP:        snap.Vitals.HP,
				HPMax:     snap.Vitals.HPMax,
				MP:        snap.Vitals.MP,
				MPMax:     snap.Vitals.MPMax,
				RoomVnum:  snap.Vitals.RoomVnum,
				RoomName:  snap.Vitals.RoomName,
				AreaName:  snap.Vitals.AreaName,
				InCombat:  snap.Vitals.InCombat,
				Autonomy:  snap.Autonomy,
			})
		}
		return marshalOK(DaemonStatus{
			PID:             os.Getpid(),
			Version:         s.version,
			UptimeSec:       time.Since(s.startedAt).Seconds(),
			SocketPath:      s.socketPath,
			MCPURL:          s.mcpURL,
			AttachedClients: s.ClientCount(),
			Sessions:        rows,
		})

	case "shutdown":
		s.shutdownOnce.Do(func() { close(s.shutdownCh) })
		return marshalOK(map[string]any{"stopping": true})

	case "attach_snapshot":
		names := s.local.SessionNames()
		snaps := make(map[string]tui.SessionSnapshot, len(names))
		for _, n := range names {
			if sn, ok := s.local.SessionSnapshot(n); ok {
				snaps[n] = sn
			}
		}
		var resetGen uint64
		if s.mgr != nil && s.mgr.Perf != nil {
			resetGen = s.mgr.Perf.TUIResetGen()
		}
		return marshalOK(AttachSnapshot{
			Config:        s.mgr.Config.Clone(),
			ActiveSession: s.local.ActiveSession(),
			SessionNames:  names,
			AIProviders:   s.local.AIProviders(),
			Layout:        s.local.LoadLayout(),
			PerfResetGen:  resetGen,
			Sessions:      snaps,
		})

	case "session_snapshot":
		var p sessionParam
		_ = json.Unmarshal(req.Params, &p)
		sn, ok := s.local.SessionSnapshot(p.Session)
		if !ok {
			return Envelope{Error: fmt.Sprintf("unknown session %q", p.Session)}
		}
		return marshalOK(sn)

	case "set_active":
		var p sessionParam
		_ = json.Unmarshal(req.Params, &p)
		ok := s.local.SetActive(p.Session)
		return marshalOK(map[string]bool{"ok": ok})

	case "handle_input":
		var p inputParam
		_ = json.Unmarshal(req.Params, &p)
		go s.local.HandleInput(p.Session, p.Line)
		return marshalOK(map[string]bool{"ok": true})

	case "output_client":
		var p inputParam
		_ = json.Unmarshal(req.Params, &p)
		s.local.OutputClient(p.Session, p.Line)
		return marshalOK(map[string]bool{"ok": true})

	case "complete_input":
		var p completeParam
		_ = json.Unmarshal(req.Params, &p)
		return marshalOK(s.local.CompleteInput(p.Session, p.Prefix))

	case "connect":
		var p connectParam
		_ = json.Unmarshal(req.Params, &p)
		if err := s.local.Connect(p.Name, p.Host, p.Port, p.UseTLS); err != nil {
			return Envelope{Error: err.Error()}
		}
		return marshalOK(map[string]bool{"ok": true})

	case "resize":
		var p resizeParam
		_ = json.Unmarshal(req.Params, &p)
		s.local.Resize(p.Width, p.Height)
		return marshalOK(map[string]bool{"ok": true})

	case "load_layout":
		return marshalOK(map[string]string{"layout": s.local.LoadLayout()})

	case "save_layout":
		var p map[string]string
		_ = json.Unmarshal(req.Params, &p)
		s.local.SaveLayout(p["layout"])
		return marshalOK(map[string]bool{"ok": true})

	case "reload_ai":
		s.local.ReloadAI()
		return marshalOK(map[string]any{"providers": s.local.AIProviders()})

	case "kill_ai":
		s.local.KillAI()
		return marshalOK(map[string]bool{"ok": true})

	case "approve_ai":
		var p map[string]string
		_ = json.Unmarshal(req.Params, &p)
		if err := s.local.ApproveAI(p["id"]); err != nil {
			return Envelope{Error: err.Error()}
		}
		return marshalOK(map[string]bool{"ok": true})

	case "deny_ai":
		var p map[string]string
		_ = json.Unmarshal(req.Params, &p)
		s.local.DenyAI(p["id"])
		return marshalOK(map[string]bool{"ok": true})

	case "configure_autonomy":
		var p autonomyParam
		_ = json.Unmarshal(req.Params, &p)
		s.local.ConfigureAutonomy(p.Session, p.Mode, p.Rate, p.Blocked)
		return marshalOK(map[string]bool{"ok": true})

	case "render_left_panel":
		var p panelParam
		_ = json.Unmarshal(req.Params, &p)
		return marshalOK(map[string]string{"text": s.local.RenderLeftPanel(p.Session, p.Width)})

	case "render_right_panel":
		var p panelParam
		_ = json.Unmarshal(req.Params, &p)
		return marshalOK(map[string]string{"text": s.local.RenderRightPanel(p.Session, p.Width)})

	case "render_map_text":
		var p mapTextParam
		_ = json.Unmarshal(req.Params, &p)
		return marshalOK(map[string]string{"text": s.local.RenderMapText(p.Session, p.Vnum, p.W, p.H, p.Style, p.Wild)})

	case "render_map_tile":
		var p mapTileParam
		_ = json.Unmarshal(req.Params, &p)
		img := s.local.RenderMapTile(p.Session, p.Vnum, p.W, p.H, p.TileZoom)
		b64, err := encodeRGBA(img)
		if err != nil {
			return Envelope{Error: err.Error()}
		}
		return marshalOK(map[string]string{"png_b64": b64})

	case "room_at_cell":
		var p roomAtCellParam
		_ = json.Unmarshal(req.Params, &p)
		room, found := s.local.RoomAtCell(p.Session, p.CenterVnum, p.W, p.H, p.Col, p.Row, p.Style, p.TileZoom, p.Wild)
		return marshalOK(roomAtCellResult{Found: found, Room: room})

	case "find_path":
		var p findPathParam
		_ = json.Unmarshal(req.Params, &p)
		path, found := s.local.FindPath(p.Session, p.FromVnum, p.ToVnum, p.CharLevel)
		return marshalOK(findPathResult{Found: found, Path: path})

	case "world_version":
		var p sessionParam
		_ = json.Unmarshal(req.Params, &p)
		ver, cnt := s.local.WorldVersion(p.Session)
		return marshalOK(worldVersionResult{Version: ver, RoomCount: cnt})

	case "import_world":
		var p importWorldParam
		_ = json.Unmarshal(req.Params, &p)
		note, err := s.local.ImportLegacyWorld(p.WorldPath, p.LocsPath, p.MUDName)
		if err != nil {
			return Envelope{Error: err.Error()}
		}
		return marshalOK(map[string]string{"note": note})

	case "report_tui_perf":
		var p reportTUIPerfParam
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return Envelope{Error: err.Error()}
		}
		var resetGen uint64
		if s.mgr != nil && s.mgr.Perf != nil {
			resetGen = s.mgr.Perf.TUIResetGen()
			if p.ResetGen == resetGen {
				s.mgr.Perf.SetRemoteTUI(p.Snapshot)
			}
		}
		return marshalOK(reportTUIPerfResult{ResetGen: resetGen})

	default:
		return Envelope{Error: fmt.Sprintf("unknown method %q", req.Method)}
	}
}
