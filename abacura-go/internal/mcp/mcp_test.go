package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

type stubBridge struct{}

func (stubBridge) SessionNames() []string                                            { return []string{"kensho"} }
func (stubBridge) SessionExists(name string) bool                                    { return name == "kensho" }
func (stubBridge) SessionConnected(name string) bool                                 { return true }
func (stubBridge) SessionVitals(name string) mud.GenericVitals                       { return mud.GenericVitals{Name: "Kensho", HP: 900, HPMax: 1000, RoomVnum: "3001"} }
func (stubBridge) SessionGMCP(name string) map[string]any                            { return nil }
func (stubBridge) SessionItems(name, loc string) []map[string]any                    { return nil }
func (stubBridge) SessionMSDP(name string) map[string]any                            { return nil }
func (stubBridge) SessionRecentLines(name string, limit int) []string                { return []string{"Market Square"} }
func (stubBridge) SessionCommsLines(name string, limit int) []string                 { return nil }
func (stubBridge) PerfSnapshot(session string) perf.PerfSnapshot                     { return perf.PerfSnapshot{} }
func (stubBridge) ResetPerf(session string)                                          {}
func (stubBridge) SearchLogs(ctx context.Context, s, q string, l int) ([]string, error) { return nil, nil }
func (stubBridge) WorldForSession(name string) *atlas.World                          { return atlas.NewWorld("kallisti", nil) }
func (stubBridge) ExecuteCommand(session, cmd string) error                          { return nil }
func (stubBridge) QueueCommand(session, q, cmd string) (uint64, error)               { return 1, nil }
func (stubBridge) FlushAITasks(session string) int                                   { return 0 }
func (stubBridge) InstallLuaScript(session, scriptName, code string) (string, error) { return "", nil }
func (stubBridge) OutputClient(session, text string)                                 {}
func (stubBridge) ScriptDir() string                                                 { return "" }

func TestMCPServerLoopbackSecurityAndStdioBridge(t *testing.T) {
	guardrails := ai.NewGuardrails(nil, nil)
	svc := ai.NewService(ai.NewRouter(config.AIConfig{}), guardrails, stubBridge{}, nil)

	// Non-loopback bind must be rejected!
	if _, err := NewServer(svc, "0.0.0.0:7331", ""); err == nil {
		t.Fatalf("expected non-loopback bind to be refused")
	}

	srv, err := NewServer(svc, "127.0.0.1:0", "secret-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Pipe initialize + tools/list + tools/call (get_session_state) through RunStdioBridge!
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_session_state","arguments":{"session":"kensho"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send_command","arguments":{"session":"kensho","command":"look"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := RunStdioBridge(srv.URL(), "secret-token", strings.NewReader(input), &out); err != nil {
		t.Fatalf("RunStdioBridge: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	// Verify response #3 contains Kensho's live state.
	var r3 struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &r3); err != nil {
		t.Fatal(err)
	}
	if len(r3.Result.Content) == 0 || !strings.Contains(r3.Result.Content[0].Text, `"Kensho"`) || !strings.Contains(r3.Result.Content[0].Text, `"3001"`) {
		t.Fatalf("expected Kensho state in MCP tool response, got: %s", lines[2])
	}

	// Verify response #4 was DENIED by read-only guardrail.
	if !strings.Contains(lines[3], "DENIED") {
		t.Fatalf("expected send_command in read-only mode to be DENIED, got: %s", lines[3])
	}
}
