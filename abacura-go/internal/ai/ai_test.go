package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

type fakeBridge struct {
	sent      []string
	installed map[string]string
	flushed   int
}

func (f *fakeBridge) SessionNames() []string                                            { return []string{"kensho"} }
func (f *fakeBridge) SessionExists(name string) bool                                    { return name == "kensho" }
func (f *fakeBridge) SessionConnected(name string) bool                                 { return true }
func (f *fakeBridge) SessionVitals(name string) mud.GenericVitals                       { return mud.GenericVitals{Name: "Kensho", HP: 400, HPMax: 500, RoomName: "Market Square", RoomVnum: "3001"} }
func (f *fakeBridge) SessionGMCP(name string) map[string]any                            { return nil }
func (f *fakeBridge) SessionItems(name, loc string) []map[string]any                    { return nil }
func (f *fakeBridge) SessionMSDP(name string) map[string]any                            { return nil }
func (f *fakeBridge) SessionRecentLines(name string, limit int) []string                { return []string{"A goblin snarls at you!"} }
func (f *fakeBridge) SessionCommsLines(name string, limit int) []string                 { return []string{"Bob tells you, 'meet at recall'"} }
func (f *fakeBridge) PerfSnapshot(session string) perf.PerfSnapshot                     { return perf.PerfSnapshot{} }
func (f *fakeBridge) ResetPerf(session string)                                          {}
func (f *fakeBridge) SearchLogs(ctx context.Context, s, q string, l int) ([]string, error) { return []string{"hit: " + q}, nil }
func (f *fakeBridge) WorldForSession(name string) *atlas.World                          { return atlas.NewWorld("kallisti", nil) }
func (f *fakeBridge) BestiaryForSession(name string) *bestiary.Registry                 { return bestiary.NewRegistry("kallisti", nil) }
func (f *fakeBridge) ExecuteCommand(session, cmd string) error                          { f.sent = append(f.sent, cmd); return nil }
func (f *fakeBridge) QueueCommand(session, q, cmd string) (uint64, error)               { f.sent = append(f.sent, q+":"+cmd); return 1, nil }
func (f *fakeBridge) FlushAITasks(session string) int                                   { f.flushed++; return 1 }
func (f *fakeBridge) OutputClient(session, text string)                                 {}
func (f *fakeBridge) ScriptDir() string                                                 { return "" }
func (f *fakeBridge) InstallLuaScript(session, scriptName, code string) (string, error) {
	if f.installed == nil {
		f.installed = make(map[string]string)
	}
	f.installed[scriptName] = code
	return "memory:" + scriptName, nil
}

func TestGuardrailsAutonomyDenylistRateLimitAndKillSwitch(t *testing.T) {
	g := NewGuardrails(nil, nil)
	g.ConfigureSession("kensho", config.AutonomyReadOnly, 2.0, []string{"nuke"})

	// Read-only denies everything.
	if dec, _ := g.Evaluate("kensho", "copilot", "command", "look"); dec != DecisionDeny {
		t.Fatalf("expected read-only deny, got %v", dec)
	}

	// Confirm mode requires approval, except denylisted commands are ALWAYS denied.
	g.SetMode("kensho", config.AutonomyConfirm)
	if dec, _ := g.Evaluate("kensho", "copilot", "command", "delete yes"); dec != DecisionDeny {
		t.Fatalf("expected denylist deny on 'delete yes', got %v", dec)
	}
	if dec, _ := g.Evaluate("kensho", "copilot", "command", "nuke town"); dec != DecisionDeny {
		t.Fatalf("expected custom denylist deny on 'nuke town', got %v", dec)
	}
	if dec, _ := g.Evaluate("kensho", "copilot", "command", "look"); dec != DecisionConfirm {
		t.Fatalf("expected confirm decision on 'look', got %v", dec)
	}

	ran := false
	id := g.EnqueueConfirmation(PendingAction{
		Session: "kensho",
		Actor:   "copilot",
		Kind:    "command",
		Payload: "look",
		Summary: "look",
		Execute: func() error { ran = true; return nil },
	})
	if _, err := g.Approve(id); err != nil || !ran {
		t.Fatalf("expected Approve to execute action, err=%v ran=%v", err, ran)
	}

	// Autonomous mode allows within rate limit, then throttles.
	g.SetMode("kensho", config.AutonomyAutonomous)
	allowed := 0
	for i := 0; i < 6; i++ {
		if dec, _ := g.Evaluate("kensho", "agent", "command", "cast heal"); dec == DecisionAllow {
			allowed++
		}
	}
	if allowed == 0 || allowed >= 6 {
		t.Fatalf("expected rate limiter to allow burst then throttle, got %d/6", allowed)
	}

	// KillAll drops every session back to read-only and fires kill hooks.
	hookFired := false
	g.RegisterKillHook(func() { hookFired = true })
	g.EnqueueConfirmation(PendingAction{Session: "kensho", Summary: "pending"})
	dropped := g.KillAll()
	if !hookFired || dropped != 1 || g.Mode("kensho") != config.AutonomyReadOnly {
		t.Fatalf("KillAll failed: hook=%v dropped=%d mode=%s", hookFired, dropped, g.Mode("kensho"))
	}
}

func TestProvidersAndToolCallingAndLuaAuthoring(t *testing.T) {
	// Mock OpenAI, Anthropic, and Gemini endpoints in one httptest server.
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			calls++
			w.Header().Set("Content-Type", "application/json")
			if calls == 1 {
				// Round 1: request send_command tool.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"id":   "tc-1",
								"type": "function",
								"function": map[string]any{
									"name":      "send_command",
									"arguments": `{"session":"kensho","command":"cast heal"}`,
								},
							}},
						},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role":    "assistant",
						"content": "Cast heal executed!",
					},
				}},
			})

		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			// Anthropic mock returning Lua code block for AuthorLua.
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []map[string]any{{
					"type": "text",
					"text": "```lua\non_action('^You are hungry', function() send('eat bread') end)\n```",
				}},
			})

		case strings.Contains(r.URL.Path, ":generateContent"):
			// Gemini mock returning digest bullet points.
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{{
					"content": map[string]any{
						"parts": []map[string]any{{"text": "- Bob asked to meet at recall."}},
					},
				}},
			})
		}
	}))
	defer srv.Close()

	cfg := config.AIConfig{
		Enabled: true,
		Routing: config.AIRoutingConfig{
			ChatModel:   "oa",
			AuthorModel: "anth",
			DigestModel: "gem",
		},
		Providers: map[string]config.AIProviderEntry{
			"oa":   {Kind: "openai", BaseURL: srv.URL, Model: "gpt-test"},
			"anth": {Kind: "anthropic", BaseURL: srv.URL, Model: "claude-test"},
			"gem":  {Kind: "gemini", BaseURL: srv.URL, Model: "gemini-test"},
		},
	}

	bridge := &fakeBridge{}
	guardrails := NewGuardrails(nil, nil)
	guardrails.ConfigureSession("kensho", config.AutonomyAutonomous, 10, nil)
	svc := NewService(NewRouter(cfg), guardrails, bridge, nil)

	// 1. Copilot chat with OpenAI tool calling.
	reply, err := svc.Chat(context.Background(), "kensho", "Heal me!", nil)
	if err != nil || reply != "Cast heal executed!" {
		t.Fatalf("Chat = (%q, %v)", reply, err)
	}
	if len(bridge.sent) != 1 || bridge.sent[0] != "cast heal" {
		t.Fatalf("expected 'cast heal' sent via tool call, got %v", bridge.sent)
	}

	// 2. AI Lua authoring via Anthropic + syntax validation + hot-load.
	code, status, err := svc.AuthorLua(context.Background(), "kensho", "eat.lua", "auto eat bread when hungry")
	if err != nil || !strings.HasPrefix(status, "EXECUTED") || !strings.Contains(code, "eat bread") {
		t.Fatalf("AuthorLua = (%q, %q, %v)", code, status, err)
	}
	if bridge.installed["eat.lua"] == "" {
		t.Fatalf("expected eat.lua to be installed")
	}

	// 3. Background digest via Gemini.
	digest, err := svc.Digest(context.Background(), "kensho", "comms")
	if err != nil || !strings.Contains(digest, "Bob") {
		t.Fatalf("Digest = (%q, %v)", digest, err)
	}
}

func TestRouterAutoDetectsEnvKeys(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-ant-key")
	t.Setenv("GEMINI_API_KEY", "test-gem-key")
	r := NewRouter(config.AIConfig{})
	if len(r.ProviderNames()) < 2 {
		t.Fatalf("expected auto-detected env providers, got %v", r.ProviderNames())
	}
	if _, err := r.For(TaskChat); err != nil {
		t.Fatalf("expected TaskChat to resolve auto-detected provider, got %v", err)
	}
}
