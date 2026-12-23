package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/engine"
	"github.com/perlsaiyan/abacura/abacura-go/internal/tui"
)

func TestDaemonMultiClientAttachDetachScrollbackAndMaps(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "abacura.sock")

	// Seed a stale socket file to verify Server cleans it up cleanly.
	if err := os.WriteFile(sock, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write stale sock: %v", err)
	}

	cfg := config.DefaultConfig()
	mgr := engine.NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	ses := mgr.CreateSession("pif", config.SessionConfig{MUD: "kallisti", CommandChar: "#"})
	ses.OutputClient("Welcome to daemon test!")

	// Seed two connected rooms in Atlas so we test map text, map PNG tile, RoomAtCell, and FindPath over Unix socket.
	w := ses.World()
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "3001", AreaName: "Midgaard City", Name: "The Temple Of Midgaard", Terrain: "Inside",
		Exits: map[string]atlas.Exit{"south": {FromVnum: "3001", Direction: "south", ToVnum: "3005"}},
	})
	w.UpsertRoom(atlas.Room{
		MUD: "kallisti", Vnum: "3005", AreaName: "Midgaard City", Name: "The Temple Plaza", Terrain: "City",
		Exits: map[string]atlas.Exit{"north": {FromVnum: "3005", Direction: "north", ToVnum: "3001"}},
	})

	srv := NewServer(mgr, sock, "2.0.0-test", "http://127.0.0.1:7331/mcp")
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer srv.Close()

	// Starting a second daemon on the same live socket must fail cleanly.
	srv2 := NewServer(mgr, sock, "2.0.0-test", "")
	if err := srv2.Start(); err == nil {
		_ = srv2.Close()
		t.Fatalf("expected second daemon on live socket to be rejected")
	}

	// 1. Attach Client 1 and verify full hydration + scrollback replay + status.
	c1, err := Dial(sock)
	if err != nil {
		t.Fatalf("Dial c1: %v", err)
	}
	defer c1.Close()

	var c1Mu sync.Mutex
	var c1Events []engine.UIEvent
	c1.SetEventHandler(func(ev engine.UIEvent) {
		c1Mu.Lock()
		c1Events = append(c1Events, ev)
		c1Mu.Unlock()
	})

	snap1, err := c1.Attach()
	if err != nil {
		t.Fatalf("c1.Attach: %v", err)
	}
	pifSnap, ok := snap1.Sessions["pif"]
	if !ok || len(pifSnap.Scrollback) == 0 {
		t.Fatalf("expected pif scrollback in attach snapshot, got %+v", snap1.Sessions)
	}
	if !strings.Contains(pifSnap.Scrollback[0].Stripped, "Welcome to daemon test!") {
		t.Fatalf("unexpected scrollback[0]: %q", pifSnap.Scrollback[0].Stripped)
	}

	// Build a full Bubble Tea v2 AppModel backed by daemon.Client and verify View() renders cleanly!
	model := tui.NewAppModelWithBackend(c1)
	if view := model.View(); view.Content == "" {
		t.Fatalf("expected non-empty AppModel.View() on remote daemon backend")
	}

	// 2. Attach Client 2 simultaneously and verify broadcast to BOTH clients!
	c2, err := Dial(sock)
	if err != nil {
		t.Fatalf("Dial c2: %v", err)
	}
	defer c2.Close()

	var c2Mu sync.Mutex
	var c2Events []engine.UIEvent
	c2.SetEventHandler(func(ev engine.UIEvent) {
		c2Mu.Lock()
		c2Events = append(c2Events, ev)
		c2Mu.Unlock()
	})
	if _, err := c2.Attach(); err != nil {
		t.Fatalf("c2.Attach: %v", err)
	}

	if st, err := c1.Status(); err != nil || st.AttachedClients != 2 || len(st.Sessions) < 2 {
		t.Fatalf("unexpected status: err=%v st=%+v", err, st)
	}

	// Send #perf via Client 1 -> both Client 1 and Client 2 must receive the live output lines!
	c1.HandleInput("pif", "#perf")

	waitForText := func(mu *sync.Mutex, evs *[]engine.UIEvent, needle string) bool {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			for _, e := range *evs {
				if strings.Contains(e.Stripped, needle) {
					mu.Unlock()
					return true
				}
			}
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
		}
		return false
	}
	if !waitForText(&c1Mu, &c1Events, "[perf]") {
		t.Fatalf("Client 1 did not receive live #perf output")
	}
	if !waitForText(&c2Mu, &c2Events, "[perf]") {
		t.Fatalf("Client 2 did not receive broadcast #perf output")
	}

	// 3. Test Atlas map text, PNG pixel-tile rendering, and FindPath over Unix socket!
	mapTxt := c1.RenderMapText("pif", "3001", 24, 10, atlas.MapStyleAuto, false)
	if mapTxt == "" {
		t.Fatalf("expected non-empty RenderMapText over daemon")
	}
	tileImg := c1.RenderMapTile("pif", "3001", 20, 10, 16)
	if tileImg == nil || tileImg.Bounds().Dx() <= 0 || tileImg.Bounds().Dy() <= 0 {
		t.Fatalf("expected valid PNG-decoded RenderMapTile over daemon, got %v", tileImg)
	}
	path, found := c1.FindPath("pif", "3001", "3005", 50)
	if !found || path == nil || len(path.Commands()) != 1 || path.Commands()[0] != "s" {
		t.Fatalf("FindPath over daemon failed: found=%v path=%+v", found, path)
	}

	// 4. Detach Client 1 -> daemon & session stay alive, Client 2 continues receiving events!
	_ = c1.Close()
	time.Sleep(50 * time.Millisecond)

	ses.OutputClient("Message while c1 detached")
	if !waitForText(&c2Mu, &c2Events, "Message while c1 detached") {
		t.Fatalf("Client 2 stopped receiving events after Client 1 detached")
	}

	// 5. Re-attach Client 3 -> receives full scrollback including the message emitted while detached!
	c3, err := Dial(sock)
	if err != nil {
		t.Fatalf("Dial c3: %v", err)
	}
	defer c3.Close()
	snap3, err := c3.Attach()
	if err != nil {
		t.Fatalf("c3.Attach: %v", err)
	}
	foundDetached := false
	for _, l := range snap3.Sessions["pif"].Scrollback {
		if strings.Contains(l.Stripped, "Message while c1 detached") {
			foundDetached = true
			break
		}
	}
	if !foundDetached {
		t.Fatalf("Client 3 re-attach scrollback missed message emitted while detached")
	}

	// 6. Request clean daemon shutdown via RPC -> ShutdownChan closes promptly!
	if err := c3.RequestShutdown(); err != nil {
		t.Fatalf("RequestShutdown: %v", err)
	}
	select {
	case <-srv.ShutdownChan():
	case <-time.After(2 * time.Second):
		t.Fatalf("daemon ShutdownChan did not close after shutdown RPC")
	}
	_ = srv.Close()
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected socket file to be removed on srv.Close(), stat err=%v", err)
	}
}
