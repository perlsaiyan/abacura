package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/daemon"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mcp"
	"github.com/perlsaiyan/abacura/abacura-go/internal/migrate"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
	"github.com/perlsaiyan/abacura/abacura-go/internal/updater"
	"github.com/perlsaiyan/abacura/abacura-go/internal/version"
)

func main() {
	updater.CleanupOldBinary()

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon":
			runDaemon(os.Args[2:])
			return
		case "attach":
			runAttach(os.Args[2:])
			return
		case "status":
			runStatus(os.Args[2:])
			return
		case "stop":
			runStop(os.Args[2:])
			return
		case "update":
			runUpdate(os.Args[2:])
			return
		case "import":
			runImport(os.Args[2:])
			return
		case "mcp-bridge":
			runMCPBridge(os.Args[2:])
			return
		}
	}

	var (
		cfgPath      = flag.String("config", "", "Path to config.toml (default: ~/.config/abacura/config.toml)")
		startSession = flag.String("start", "", "Comma-separated session name(s) to auto-connect on startup (e.g. kensho,alt)")
		startAll     = flag.Bool("start-all", false, "Auto-connect all sessions marked auto_connect = true in config.toml")
		enableMCP    = flag.Bool("mcp", false, "Enable the local 127.0.0.1 Streamable HTTP MCP server")
		mcpAddr      = flag.String("mcp-addr", "", "Override local MCP bind address (default from config: 127.0.0.1:7331)")
		pprofAddr    = flag.String("pprof", "", "Optional localhost HTTP pprof bind address (e.g. 127.0.0.1:6060)")
		showVersion  = flag.Bool("version", false, "Print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("abacura %s\n", version.Version)
		return
	}

	if closePprof := startPprof(*pprofAddr, "abacura"); closePprof != nil {
		defer closePprof()
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura: %v\n", err)
		os.Exit(1)
	}
	if *enableMCP {
		cfg.MCP.Enabled = true
	}
	if *mcpAddr != "" {
		cfg.MCP.BindAddr = *mcpAddr
	}

	store, err := storage.Open(cfg.DBPath(), cfg.Global.RingSize)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura: open database: %v\n", err)
		os.Exit(1)
	}

	mgr := engine.NewManager(cfg, store, nil)
	defer mgr.Shutdown()

	var mcpSrv *mcp.Server
	if cfg.MCP.Enabled {
		mcpSrv, err = mcp.NewServer(mgr.AI, cfg.MCP.BindAddr, cfg.MCP.AuthToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "abacura: mcp init: %v\n", err)
			os.Exit(1)
		}
		if err := mcpSrv.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "abacura: mcp start: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = mcpSrv.Close() }()
	}

	if nullSes, ok := mgr.Session("null"); ok {
		msg := fmt.Sprintf("Abacura Go v%s — press F9 (or type #setup) to manage sessions/AI, or #help for commands", version.Version)
		if mcpSrv != nil {
			msg += fmt.Sprintf("\n# Local MCP server listening on %s", mcpSrv.URL())
		}
		if len(cfg.Sessions) == 0 {
			msg += "\n# Tip: No sessions configured yet — press F9 to add one and connect in seconds!"
		}
		nullSes.OutputClient(msg)
	}

	model := tui.NewAppModel(mgr)
	prog := tea.NewProgram(model, tuiProgramOptions()...)

	uiEvents := make(chan engine.UIEvent, 2048)
	done := make(chan struct{})
	go runUIEventPump(prog.Send, uiEvents, nil, done, 16*time.Millisecond)
	defer close(done)

	mgr.SetUISink(func(ev engine.UIEvent) {
		select {
		case uiEvents <- ev:
		default:
		}
	})

	startConfiguredSessions(mgr, cfg, *startAll, *startSession)

	if _, err := prog.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura: %v\n", err)
		os.Exit(1)
	}
}

func tuiProgramOptions() []tea.ProgramOption {
	if os.Getenv("NO_COLOR") != "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ABACURA_COLOR"))) {
	case "truecolor", "24bit":
		return []tea.ProgramOption{tea.WithColorProfile(colorprofile.TrueColor)}
	case "256", "ansi256":
		return []tea.ProgramOption{tea.WithColorProfile(colorprofile.ANSI256)}
	case "16", "ansi":
		return []tea.ProgramOption{tea.WithColorProfile(colorprofile.ANSI)}
	case "none", "ascii":
		return []tea.ProgramOption{tea.WithColorProfile(colorprofile.Ascii)}
	}
	// Modern terminals (including tmux/screen/SSH sessions where COLORTERM wasn't forwarded)
	// support 24-bit TrueColor; Bubble Tea v2 otherwise downsamples TERM=*-256color to ANSI256
	// causing chunky banding on smooth RGB gradient gauges.
	term := strings.ToLower(os.Getenv("TERM"))
	if term != "" && term != "dumb" && term != "linux" && term != "vt100" {
		return []tea.ProgramOption{tea.WithColorProfile(colorprofile.TrueColor)}
	}
	return nil
}

func startConfiguredSessions(mgr *engine.Manager, cfg *config.Config, startAll bool, startSession string) {
	var toStart []string
	if startAll {
		toStart = append(toStart, cfg.AutoConnectSessions()...)
	}
	if startSession != "" {
		for _, part := range strings.Split(startSession, ",") {
			if name := strings.TrimSpace(part); name != "" {
				toStart = append(toStart, name)
			}
		}
	}
	if len(toStart) == 0 {
		return
	}
	go func(names []string) {
		for _, name := range names {
			if _, err := mgr.Connect(name, "", 0, false); err != nil {
				if nullSes, ok := mgr.Session("null"); ok {
					nullSes.OutputClient(fmt.Sprintf("# Auto-start failed for %q: %v", name, err))
				}
			}
		}
	}(toStart)
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to config.toml (default: ~/.config/abacura/config.toml)")
	sockPath := fs.String("socket", "", "Unix domain socket path (default: ~/.local/share/abacura/abacura.sock)")
	startSession := fs.String("start", "", "Comma-separated session name(s) to auto-connect")
	startAll := fs.Bool("start-all", false, "Auto-connect all sessions marked auto_connect = true")
	enableMCP := fs.Bool("mcp", false, "Enable the local 127.0.0.1 Streamable HTTP MCP server")
	mcpAddr := fs.String("mcp-addr", "", "Override local MCP bind address")
	pprofAddr := fs.String("pprof", "", "Optional localhost HTTP pprof bind address (e.g. 127.0.0.1:6060)")
	_ = fs.Parse(args)

	if closePprof := startPprof(*pprofAddr, "abacura daemon"); closePprof != nil {
		defer closePprof()
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura daemon: %v\n", err)
		os.Exit(1)
	}
	if *enableMCP {
		cfg.MCP.Enabled = true
	}
	if *mcpAddr != "" {
		cfg.MCP.BindAddr = *mcpAddr
	}

	store, err := storage.Open(cfg.DBPath(), cfg.Global.RingSize)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura daemon: open database: %v\n", err)
		os.Exit(1)
	}

	mgr := engine.NewManager(cfg, store, nil)
	defer mgr.Shutdown()

	var mcpSrv *mcp.Server
	mcpURL := ""
	if cfg.MCP.Enabled {
		mcpSrv, err = mcp.NewServer(mgr.AI, cfg.MCP.BindAddr, cfg.MCP.AuthToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "abacura daemon: mcp init: %v\n", err)
			os.Exit(1)
		}
		if err := mcpSrv.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "abacura daemon: mcp start: %v\n", err)
			os.Exit(1)
		}
		mcpURL = mcpSrv.URL()
		defer func() { _ = mcpSrv.Close() }()
	}

	srv := daemon.NewServer(mgr, *sockPath, version.Version, mcpURL)
	if err := srv.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura daemon: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = srv.Close() }()

	if nullSes, ok := mgr.Session("null"); ok {
		msg := fmt.Sprintf("Abacura Go Daemon v%s listening on %s", version.Version, srv.SocketPath())
		if mcpURL != "" {
			msg += fmt.Sprintf("\n# Local MCP server listening on %s", mcpURL)
		}
		nullSes.OutputClient(msg)
	}

	fmt.Fprintf(os.Stderr, "abacura daemon v%s (pid=%d) listening on %s\n", version.Version, os.Getpid(), srv.SocketPath())
	if mcpURL != "" {
		fmt.Fprintf(os.Stderr, "abacura daemon: MCP listening on %s\n", mcpURL)
	}
	fmt.Fprintf(os.Stderr, "abacura daemon: run `abacura attach` to open the TUI, or `abacura stop` to shut down.\n")

	startConfiguredSessions(mgr, cfg, *startAll, *startSession)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case sig := <-sigCh:
		fmt.Fprintf(os.Stderr, "abacura daemon: received %v, shutting down cleanly...\n", sig)
	case <-srv.ShutdownChan():
		fmt.Fprintf(os.Stderr, "abacura daemon: shutdown requested via RPC, stopping cleanly...\n")
	}
}

func runAttach(args []string) {
	fs := flag.NewFlagSet("attach", flag.ExitOnError)
	sockPath := fs.String("socket", "", "Unix domain socket path (default: ~/.local/share/abacura/abacura.sock)")
	pprofAddr := fs.String("pprof", "", "Optional localhost HTTP pprof bind address (e.g. 127.0.0.1:6061)")
	_ = fs.Parse(args)

	if closePprof := startPprof(*pprofAddr, "abacura attach"); closePprof != nil {
		defer closePprof()
	}

	client, err := daemon.Dial(*sockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura attach: %v\n(hint: start the daemon first with `abacura daemon --start-all --mcp`)\n", err)
		os.Exit(1)
	}
	defer func() { _ = client.Close() }()

	if _, err := client.Attach(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura attach: %v\n", err)
		os.Exit(1)
	}

	model := tui.NewAppModelWithBackend(client)
	prog := tea.NewProgram(model, tuiProgramOptions()...)

	uiEvents := make(chan engine.UIEvent, 2048)
	done := make(chan struct{})
	go runUIEventPump(prog.Send, uiEvents, client.Closed(), done, 16*time.Millisecond)
	defer close(done)

	client.SetEventHandler(func(ev engine.UIEvent) {
		select {
		case uiEvents <- ev:
		default:
		}
	})

	if _, err := prog.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura attach: %v\n", err)
		os.Exit(1)
	}
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	sockPath := fs.String("socket", "", "Unix domain socket path (default: ~/.local/share/abacura/abacura.sock)")
	_ = fs.Parse(args)

	client, err := daemon.Dial(*sockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura status: daemon not running (%v)\n", err)
		os.Exit(1)
	}
	defer func() { _ = client.Close() }()

	st, err := client.Status()
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura status: %v\n", err)
		os.Exit(1)
	}

	uptime := time.Duration(st.UptimeSec * float64(time.Second)).Round(time.Second)
	fmt.Printf("Abacura Daemon v%s (pid=%d, uptime=%s, attached=%d)\n", st.Version, st.PID, uptime, st.AttachedClients)
	fmt.Printf("  Socket: %s\n", st.SocketPath)
	if st.MCPURL != "" {
		fmt.Printf("  MCP:    %s\n", st.MCPURL)
	}
	fmt.Printf("  Sessions (%d):\n", len(st.Sessions))
	for _, s := range st.Sessions {
		conn := "offline"
		if s.Connected {
			conn = "online"
		}
		combat := ""
		if s.InCombat {
			combat = " [COMBAT]"
		}
		room := s.RoomName
		if s.RoomVnum != "" {
			room = fmt.Sprintf("[%s] %s", s.RoomVnum, s.RoomName)
		}
		fmt.Printf("    %-14s %-7s HP:%d/%d MP:%d/%d  %s%s\n",
			s.Name, conn, s.HP, s.HPMax, s.MP, s.MPMax, room, combat)
	}
}

func runStop(args []string) {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	sockPath := fs.String("socket", "", "Unix domain socket path (default: ~/.local/share/abacura/abacura.sock)")
	_ = fs.Parse(args)

	client, err := daemon.Dial(*sockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura stop: daemon not running (%v)\n", err)
		os.Exit(1)
	}
	defer func() { _ = client.Close() }()

	if err := client.RequestShutdown(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura stop: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Abacura daemon shutdown requested.")
}

func runImport(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to config.toml")
	legacyCfg := fs.String("legacy-config", "", "Path to legacy Python ~/.abacura config file")
	worldDB := fs.String("world-db", "", "Path to legacy Python world.db SQLite file")
	locsTOML := fs.String("locations", "", "Path to legacy locations.toml file")
	mudName := fs.String("mud", "kallisti", "Target MUD namespace in abacura.db")
	_ = fs.Parse(args)

	if *legacyCfg == "" && *worldDB == "" && *locsTOML == "" {
		fmt.Fprintln(os.Stderr, "usage: abacura import [--legacy-config ~/.abacura] [--world-db /path/to/world.db] [--locations /path/to/locations.toml] [--mud kallisti]")
		os.Exit(2)
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import: %v\n", err)
		os.Exit(1)
	}

	if *legacyCfg != "" {
		n, err := migrate.ImportLegacyConfig(config.ExpandPath(*legacyCfg), cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import legacy-config: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Imported %d session(s) into %s\n", n, cfg.FilePath)
	}

	if *worldDB != "" || *locsTOML != "" {
		store, err := storage.Open(cfg.DBPath(), cfg.Global.RingSize)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import: open db: %v\n", err)
			os.Exit(1)
		}
		defer store.Close()

		if *worldDB != "" {
			stats, err := migrate.ImportLegacyWorld(config.ExpandPath(*worldDB), store, *mudName)
			if err != nil {
				fmt.Fprintf(os.Stderr, "import world.db: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Imported %d rooms and %d exits into %s (mud=%s)\n", stats.Rooms, stats.Exits, cfg.DBPath(), *mudName)
		}

		if *locsTOML != "" {
			n, err := migrate.ImportLegacyLocations(config.ExpandPath(*locsTOML), store, *mudName)
			if err != nil {
				fmt.Fprintf(os.Stderr, "import locations.toml: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Imported %d locations into %s (mud=%s)\n", n, cfg.DBPath(), *mudName)
		}
	}
}

func runMCPBridge(args []string) {
	fs := flag.NewFlagSet("mcp-bridge", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:7331/mcp", "Running Abacura local MCP endpoint URL")
	token := fs.String("token", "", "Optional Bearer token matching [mcp].auth_token")
	_ = fs.Parse(args)

	if err := mcp.RunStdioBridge(*url, *token, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-bridge: %v\n", err)
		os.Exit(1)
	}
}

func isImmediateUIEvent(k engine.UIEventKind) bool {
	switch k {
	case engine.UIEventQuit, engine.UIEventSessionSwitch, engine.UIEventPasswordMode,
		engine.UIEventOpenSetup, engine.UIEventThemeChange:
		return true
	default:
		return false
	}
}

// runUIEventPump coalesces rapid bursts of engine.UIEvent values into EngineBatchMsg frames
// capped at ~1/interval (60fps default) while dispatching idle/interactive events with zero added latency.
func runUIEventPump(send func(tea.Msg), uiEvents <-chan engine.UIEvent, closed <-chan struct{}, done <-chan struct{}, interval time.Duration) {
	if interval <= 0 {
		interval = 16 * time.Millisecond
	}
	const maxBatch = 256

	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	var (
		batch       []engine.UIEvent
		lastSend    time.Time
		timerActive bool
	)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		out := batch
		batch = nil
		if timerActive {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerActive = false
		}
		lastSend = time.Now()
		send(tui.EngineBatchMsg{Events: out})
	}

	for {
		select {
		case <-done:
			return
		case <-closed:
			flush()
			send(tui.EngineMsg{Event: engine.UIEvent{Kind: engine.UIEventQuit}})
			return
		case <-timer.C:
			timerActive = false
			flush()
		case ev := <-uiEvents:
			immediate := isImmediateUIEvent(ev.Kind)
			batch = append(batch, ev)
			// Opportunistically drain any already-buffered events in the channel.
		drain:
			for len(batch) < maxBatch {
				select {
				case more := <-uiEvents:
					if isImmediateUIEvent(more.Kind) {
						immediate = true
					}
					batch = append(batch, more)
				default:
					break drain
				}
			}

			if immediate || len(batch) >= maxBatch || lastSend.IsZero() || time.Since(lastSend) >= interval {
				flush()
			} else if !timerActive {
				rem := interval - time.Since(lastSend)
				if rem <= 0 {
					flush()
				} else {
					timer.Reset(rem)
					timerActive = true
				}
			}
		}
	}
}

func isLoopbackBind(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func startPprof(addr, prefix string) func() {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	if !isLoopbackBind(addr) {
		fmt.Fprintf(os.Stderr, "%s: refusing non-loopback --pprof address %q (use 127.0.0.1:<port>)\n", prefix, addr)
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: pprof listen %s failed: %v\n", prefix, addr, err)
		return nil
	}
	srv := &http.Server{Handler: http.DefaultServeMux}
	go func() {
		_ = srv.Serve(ln)
	}()
	fmt.Fprintf(os.Stderr, "%s: pprof listening on http://%s/debug/pprof/\n", prefix, ln.Addr().String())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	checkOnly := fs.Bool("check", false, "Check for updates without installing")
	force := fs.Bool("force", false, "Reinstall latest release even if already on the same version")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	c := updater.DefaultClient()
	fmt.Printf("Checking GitHub Releases for Abacura (current: v%s)...\n", version.Version)
	info, err := c.Check(ctx, version.Version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura update: %v\n", err)
		os.Exit(1)
	}
	if !info.Available && !*force {
		fmt.Printf("Abacura is up to date (v%s; latest release: %s).\n", info.CurrentVersion, info.TagName)
		return
	}
	if *checkOnly {
		fmt.Printf("Update available: %s (you have v%s)\nDownload: %s\nRun `abacura update` to install.\n",
			info.TagName, info.CurrentVersion, info.HTMLURL)
		return
	}

	exePath, err := c.Apply(ctx, info, func(msg string) {
		fmt.Println(msg)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "abacura update: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Successfully updated %s to %s! Restart Abacura to use the new version.\n", exePath, info.TagName)
}
