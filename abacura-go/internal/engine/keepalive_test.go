package engine

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud/kallisti"
)

func TestKeepaliveCommandAndIdleGuard(t *testing.T) {
	// Spin up an in-process TCP echo/sink server to verify silent keepalive writes.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	received := make(chan string, 8)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			received <- sc.Text()
		}
	}()

	cfg := config.DefaultConfig()
	cfg.Global.DataDir = t.TempDir()
	cfg.Global.LogDir = t.TempDir()
	cfg.Global.ScriptDirs = nil

	mgr := NewManager(cfg, nil, nil)
	defer mgr.Shutdown()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port := 0
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}

	ses := mgr.CreateSession("testka", config.SessionConfig{
		Host:             host,
		Port:             port,
		MUD:              "kallisti",
		KeepaliveSeconds: 600,
	})
	ses.StartConnect()

	deadline := time.Now().Add(3 * time.Second)
	for !ses.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !ses.IsConnected() {
		t.Fatalf("session did not connect to mock server")
	}

	// 1. Not in-game yet (Kallisti login/menu) -> keepalive MUST NOT fire even after 15 min idle.
	now := time.Now().Add(15 * time.Minute)
	if ses.keepaliveCheck(now) {
		t.Fatalf("expected keepalive skipped while at Kallisti login/menu")
	}

	// 2. Simulate entering game on Kallisti.
	ka, ok := ses.Adapter.(*kallisti.Adapter)
	if !ok {
		t.Fatalf("expected kallisti adapter")
	}
	ka.OnGMCP("Char.Vitals", nil, map[string]any{"hp": 5000, "maxhp": 6500})
	ka.OnGMCP("Room.Info", nil, map[string]any{"num": "60252", "name": "An alcove"})

	// Password mode guard -> MUST NOT fire.
	ses.mu.Lock()
	ses.passwordMode = true
	ses.mu.Unlock()
	if ses.keepaliveCheck(now) {
		t.Fatalf("expected keepalive skipped in password mode")
	}
	ses.mu.Lock()
	ses.passwordMode = false
	ses.mu.Unlock()

	// 3. In-game and idle >= 600s -> sends silent newline!
	if !ses.keepaliveCheck(now) {
		t.Fatalf("expected keepalive sent when idle in-game")
	}
	select {
	case line := <-received:
		if line != "" {
			t.Fatalf("expected silent empty keepalive line, got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for keepalive line on socket")
	}

	// 4. Immediately checking again -> throttled until next interval.
	if ses.keepaliveCheck(now.Add(10 * time.Second)) {
		t.Fatalf("expected keepalive throttled right after send")
	}

	// 5. #keepalive command updates interval/command and toggles off cleanly.
	ses.HandleInput("#keepalive 120 time")
	ses.mu.RLock()
	gotSec, gotCmd := ses.Config.KeepaliveSeconds, ses.Config.KeepaliveCommand
	ses.mu.RUnlock()
	if gotSec != 120 || gotCmd != "time" {
		t.Fatalf("expected keepalive 120 'time', got %d %q", gotSec, gotCmd)
	}
	if !ses.keepaliveCheck(now.Add(130 * time.Second)) {
		t.Fatalf("expected custom keepalive command sent after 130s")
	}
	select {
	case line := <-received:
		if strings.TrimSpace(line) != "time" {
			t.Fatalf("expected 'time' keepalive, got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for custom keepalive command")
	}

	ses.HandleInput("#keepalive off")
	if ses.keepaliveCheck(now.Add(1 * time.Hour)) {
		t.Fatalf("expected keepalive disabled after #keepalive off")
	}
}
