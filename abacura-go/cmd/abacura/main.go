package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mcp"
	"github.com/perlsaiyan/abacura/abacura-go/internal/migrate"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

const version = "2.0.0-beta.1"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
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
		showVersion  = flag.Bool("version", false, "Print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("abacura %s\n", version)
		return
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
		msg := fmt.Sprintf("Abacura Go v%s — press F9 (or type #setup) to manage sessions/AI, or #help for commands", version)
		if mcpSrv != nil {
			msg += fmt.Sprintf("\n# Local MCP server listening on %s", mcpSrv.URL())
		}
		if len(cfg.Sessions) == 0 {
			msg += "\n# Tip: No sessions configured yet — press F9 to add one and connect in seconds!"
		}
		nullSes.OutputClient(msg)
	}

	model := tui.NewAppModel(mgr)
	prog := tea.NewProgram(model)

	uiEvents := make(chan engine.UIEvent, 2048)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case ev := <-uiEvents:
				prog.Send(tui.EngineMsg{Event: ev})
			}
		}
	}()
	defer close(done)

	mgr.SetUISink(func(ev engine.UIEvent) {
		select {
		case uiEvents <- ev:
		default:
		}
	})

	var toStart []string
	if *startAll {
		toStart = append(toStart, cfg.AutoConnectSessions()...)
	}
	if *startSession != "" {
		for _, part := range strings.Split(*startSession, ",") {
			if name := strings.TrimSpace(part); name != "" {
				toStart = append(toStart, name)
			}
		}
	}
	if len(toStart) > 0 {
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

	if _, err := prog.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "abacura: %v\n", err)
		os.Exit(1)
	}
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
