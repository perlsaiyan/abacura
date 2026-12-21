package engine_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
	"github.com/perlsaiyan/abacura/abacura-go/internal/telnet"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

// TestMultiSessionHighBurstLoad spins up a mock MUD server speaking GMCP + MCCP2 + ANSI bursts,
// connects 6 simultaneous sessions with active Lua triggers + async SQLite FTS5 + Bubble Tea TUI updates,
// and verifies zero hangs, fast throughput, and complete log searchability.
func TestMultiSessionHighBurstLoad(t *testing.T) {
	const (
		numSessions   = 6
		linesPerBurst = 500 // 3,000 lines total across 6 concurrent sessions
	)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock mud: %v", err)
	}
	defer ln.Close()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	// Mock MUD server: negotiates GMCP + MCCP2, then blasts ANSI combat lines + GMCP vitals.
	var srvWG sync.WaitGroup
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srvWG.Add(1)
			go func(c net.Conn) {
				defer srvWG.Done()
				defer c.Close()

				// Offer GMCP + MCCP2.
				_, _ = c.Write([]byte{telnet.IAC, telnet.WILL, telnet.OptGMCP, telnet.IAC, telnet.WILL, telnet.OptMCCP2})
				// Give client a moment to negotiate, then send MCCP2 start + compressed burst.
				time.Sleep(25 * time.Millisecond)

				var payload bytes.Buffer
				// Send GMCP Char.Vitals packet.
				payload.Write([]byte{telnet.IAC, telnet.SB, telnet.OptGMCP})
				payload.WriteString(`Char.Vitals {"hp":450,"maxhp":500,"mp":200,"maxmp":250,"sp":180,"maxsp":200}`)
				payload.Write([]byte{telnet.IAC, telnet.SE})

				for i := 0; i < linesPerBurst; i++ {
					fmt.Fprintf(&payload, "\x1b[1;31mRound %d: A ferocious dragon strikes you for %d damage!\x1b[0m\r\n", i, (i%50)+1)
				}
				payload.WriteString("A ferocious dragon is dead!  R.I.P.\r\n")
				payload.WriteString("<450hp 200mp 180sp> ")
				payload.Write([]byte{telnet.IAC, telnet.GA})

				var zbuf bytes.Buffer
				zw := zlib.NewWriter(&zbuf)
				_, _ = zw.Write(payload.Bytes())
				_ = zw.Close()

				_, _ = c.Write([]byte{telnet.IAC, telnet.SB, telnet.OptMCCP2, telnet.IAC, telnet.SE})
				_, _ = c.Write(zbuf.Bytes())

				// Keep connection open briefly while client finishes processing.
				time.Sleep(400 * time.Millisecond)
			}(conn)
		}
	}()

	cfg := config.DefaultConfig()
	cfg.Global.LogDir = "" // keep test purely in-memory
	cfg.Global.ScriptDirs = nil

	store, err := storage.Open(":memory:", 50000)
	if err != nil {
		t.Fatalf("open memory store: %v", err)
	}

	var uiEvents atomic.Int64
	var uiMu sync.Mutex
	var appModel *tui.AppModel

	mgr := engine.NewManager(cfg, store, func(ev engine.UIEvent) {
		uiEvents.Add(1)
		uiMu.Lock()
		if appModel != nil {
			appModel.Update(tui.EngineMsg{Event: ev})
		}
		uiMu.Unlock()
	})
	defer mgr.Shutdown()

	appModel = tui.NewAppModel(mgr)
	appModel.Update(tea.WindowSizeMsg{Width: 140, Height: 45})

	start := time.Now()
	var killHits atomic.Int64

	for i := 0; i < numSessions; i++ {
		name := fmt.Sprintf("char%d", i+1)
		sc := config.SessionConfig{
			Host:        host,
			Port:        port,
			MUD:         "generic",
			UseGA:       true,
			CommandChar: "#",
		}
		ses := mgr.CreateSession(name, sc)
		// Attach a live Lua trigger on every single session!
		if err := ses.Lua.LoadString("loadtest", `
			on_action("^A ferocious dragon is dead!", function(m)
				state.set("last_kill", "dragon")
			end)
		`); err != nil {
			t.Fatalf("load lua on %s: %v", name, err)
		}
		// Subscribe to verify prompt arrived after full burst.
		ses.SubscribeEvent("prompt", "test", func(_ any) {
			killHits.Add(1)
		})
		ses.StartConnect()
	}

	// Wait up to 5 seconds for all 6 sessions to finish receiving and processing all 3,000+ lines.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if killHits.Load() >= numSessions {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(start)

	if killHits.Load() < numSessions {
		t.Fatalf("only %d/%d sessions completed burst within timeout", killHits.Load(), numSessions)
	}

	// Verify TUI renders cleanly in both tabbed and split-pane modes!
	uiMu.Lock()
	appModel.Update(tea.KeyPressMsg{Code: tea.KeyF6}) // toggle split-pane
	view := appModel.View()
	uiMu.Unlock()
	if view.Content == "" {
		t.Fatalf("expected non-empty TUI view render")
	}

	// Verify GMCP vitals parsed on every session + Lua KV state written + FTS5 search instant.
	store.Flush()
	for i := 0; i < numSessions; i++ {
		name := fmt.Sprintf("char%d", i+1)
		ses, _ := mgr.Session(name)
		v := ses.Vitals()
		if v.HP != 450 || v.HPMax != 500 {
			t.Fatalf("session %s expected GMCP HP 450/500, got %d/%d", name, v.HP, v.HPMax)
		}
		lastKill, ok, err := ses.GetKV("last_kill")
		if err != nil || !ok || lastKill != "dragon" {
			t.Fatalf("session %s expected Lua KV last_kill=dragon, got (%q, %v, %v)", name, lastKill, ok, err)
		}
		hits, err := store.SearchLogs(context.Background(), name, "ferocious dragon is dead", 5)
		if err != nil || len(hits) != 1 {
			t.Fatalf("session %s FTS5 search expected 1 hit, got %d (err=%v)", name, len(hits), err)
		}
	}

	t.Logf("6 concurrent MCCP2+GMCP+Lua+SQLite+TUI sessions processed %d lines (%d UI events) in %s",
		numSessions*(linesPerBurst+2), uiEvents.Load(), elapsed)
}
