package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
	"github.com/perlsaiyan/abacura/abacura-go/internal/lua"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

// EngineBridge decouples internal/ai from internal/engine to avoid circular imports.
type EngineBridge interface {
	SessionNames() []string
	SessionExists(name string) bool
	SessionConnected(name string) bool
	SessionVitals(name string) mud.GenericVitals
	SessionGMCP(name string) map[string]any
	SessionItems(name, location string) []map[string]any
	SessionMSDP(name string) map[string]any
	SessionRecentLines(name string, limit int) []string
	SessionCommsLines(name string, limit int) []string
	PerfSnapshot(session string) perf.PerfSnapshot
	ResetPerf(session string)
	SearchLogs(ctx context.Context, session, query string, limit int) ([]string, error)
	WorldForSession(name string) *atlas.World
	BestiaryForSession(name string) *bestiary.Registry
	ExecuteCommand(session, cmd string) error
	QueueCommand(session, queueName, cmd string) (uint64, error)
	FlushAITasks(session string) int
	InstallLuaScript(session, scriptName, code string) (string, error)
	OutputClient(session, text string)
	ScriptDir() string
}

// CopilotEntry is a single rendered entry in the TUI AI Copilot drawer.
type CopilotEntry struct {
	Timestamp time.Time
	Role      string // "user", "assistant", "digest", "system"
	Text      string
}

// Service orchestrates Copilot Chat, Background Digests, AI Lua Authoring, and Autonomous Agent Loops.
type Service struct {
	Router     *Router
	Guardrails *Guardrails
	Bridge     EngineBridge

	mu         sync.Mutex
	history    map[string][]Message
	drawerLogs map[string][]CopilotEntry
	agents     map[string]context.CancelFunc
	onDrawer   func(session string, entries []CopilotEntry)
}

func NewService(router *Router, guardrails *Guardrails, bridge EngineBridge, onDrawer func(session string, entries []CopilotEntry)) *Service {
	s := &Service{
		Router:     router,
		Guardrails: guardrails,
		Bridge:     bridge,
		history:    make(map[string][]Message),
		drawerLogs: make(map[string][]CopilotEntry),
		agents:     make(map[string]context.CancelFunc),
		onDrawer:   onDrawer,
	}
	guardrails.RegisterKillHook(func() {
		s.StopAllAgents()
		for _, name := range bridge.SessionNames() {
			bridge.FlushAITasks(name)
		}
	})
	return s
}

// DrawerEntries returns a copy of Copilot drawer history for session.
func (s *Service) DrawerEntries(session string) []CopilotEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CopilotEntry, len(s.drawerLogs[session]))
	copy(out, s.drawerLogs[session])
	return out
}

func (s *Service) appendDrawer(session, role, text string) {
	s.mu.Lock()
	list := append(s.drawerLogs[session], CopilotEntry{
		Timestamp: time.Now(),
		Role:      role,
		Text:      text,
	})
	if len(list) > 100 {
		list = list[len(list)-100:]
	}
	s.drawerLogs[session] = list
	snap := make([]CopilotEntry, len(list))
	copy(snap, list)
	cb := s.onDrawer
	s.mu.Unlock()

	if cb != nil {
		cb(session, snap)
	}
}

// StandardTools returns the structured MUD tool definitions exposed to Copilot & Agent loops.
func (s *Service) StandardTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "get_session_state",
			Description: "Get live vitals, room, area, combat target, and connection status for a MUD session.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string", "description": "Session name"},
				},
			},
		},
		{
			Name:        "get_recent_logs",
			Description: "Get the most recent output lines from a MUD session.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string"},
					"limit":   map[string]any{"type": "integer", "description": "Number of lines (max 80)"},
				},
			},
		},
		{
			Name:        "search_logs",
			Description: "Full-text FTS5 search over historical logs for a session.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string"},
					"query":   map[string]any{"type": "string"},
					"limit":   map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "find_path",
			Description: "Compute the shortest path in the Atlas from the session's current room to a destination vnum or bookmark.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session":     map[string]any{"type": "string"},
					"destination": map[string]any{"type": "string"},
				},
				"required": []string{"destination"},
			},
		},
		{
			Name:        "send_command",
			Description: "Send a command to a MUD session (subject to per-session autonomy policy and safety denylist).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string"},
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "queue_command",
			Description: "Enqueue a prioritized command in the session's task queue (heal, combat, nco, any, move).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string"},
					"queue":   map[string]any{"type": "string"},
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "get_items",
			Description: "Get live merged GMCP Char.Items for a location (default: 'worn'), including durability/condition.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session":  map[string]any{"type": "string"},
					"location": map[string]any{"type": "string", "description": "Item location (e.g. worn, inv, room)"},
				},
			},
		},
		{
			Name:        "get_gmcp",
			Description: "Get live GMCP telemetry for a session (pass package name like 'Char.Affects', or omit to list packages).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string"},
					"package": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "list_sessions",
			Description: "List all active MUD sessions and their vitals summary.",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "get_perf",
			Description: "Get client vs MUD latency, task queue wait times, Lua trigger/ticker timings, and TUI/map render metrics.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string", "description": "Session name"},
					"reset":   map[string]any{"type": "boolean", "description": "Reset metrics after snapshotting"},
				},
			},
		},
		{
			Name:        "search_mobs",
			Description: "Search the persistent MUD-scoped mob registry (bestiary) by name/keyword query, tag, area, or room vnum.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string", "description": "Session name"},
					"query":   map[string]any{"type": "string", "description": "Substring matching mob name, keyword, tag, area, or notes"},
					"tag":     map[string]any{"type": "string", "description": "Filter by exact tag (e.g. 'blocker', 'boss', 'aggro')"},
					"area":    map[string]any{"type": "string", "description": "Filter mobs observed in this area"},
					"room":    map[string]any{"type": "string", "description": "Filter mobs observed in this room vnum"},
					"limit":   map[string]any{"type": "integer", "description": "Max results (default 30, max 100)"},
				},
			},
		},
		{
			Name:        "get_mob",
			Description: "Fetch full bestiary details for a single mob (keywords, tags, kills/deaths, sighted rooms, notes, and custom MUD metadata).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string", "description": "Session name"},
					"name":    map[string]any{"type": "string", "description": "Mob name or normalized key"},
				},
				"required": []string{"name"},
			},
		},
	}
}

// ExecuteTool executes a tool call cleanly with full Guardrail enforcement.
func (s *Service) ExecuteTool(ctx context.Context, defaultSession, actor, name string, rawArgs json.RawMessage) string {
	var args map[string]any
	_ = json.Unmarshal(rawArgs, &args)
	if args == nil {
		args = map[string]any{}
	}
	ses := defaultSession
	if sv, ok := args["session"].(string); ok && sv != "" {
		ses = sv
	}

	switch name {
	case "get_items":
		loc, _ := args["location"].(string)
		if loc == "" {
			loc = "worn"
		}
		items := s.Bridge.SessionItems(ses, loc)
		b, _ := json.Marshal(map[string]any{
			"session":  ses,
			"location": loc,
			"count":    len(items),
			"items":    items,
		})
		return string(b)

	case "get_gmcp":
		snap := s.Bridge.SessionGMCP(ses)
		pkg, _ := args["package"].(string)
		if pkg == "" {
			pkgs := make([]string, 0, len(snap))
			for k := range snap {
				pkgs = append(pkgs, k)
			}
			sort.Strings(pkgs)
			b, _ := json.Marshal(map[string]any{"session": ses, "packages": pkgs})
			return string(b)
		}
		val, ok := snap[pkg]
		if !ok {
			return fmt.Sprintf("error: GMCP package %q not received", pkg)
		}
		b, _ := json.Marshal(val)
		return string(b)

	case "list_sessions":
		var rows []map[string]any
		for _, n := range s.Bridge.SessionNames() {
			v := s.Bridge.SessionVitals(n)
			rows = append(rows, map[string]any{
				"name":      n,
				"connected": s.Bridge.SessionConnected(n),
				"autonomy":  s.Guardrails.Mode(n),
				"hp":        fmt.Sprintf("%d/%d", v.HP, v.HPMax),
				"room":      v.RoomName,
				"room_vnum": v.RoomVnum,
				"in_combat": v.InCombat,
			})
		}
		b, _ := json.Marshal(rows)
		return string(b)

	case "get_perf":
		snap := s.Bridge.PerfSnapshot(ses)
		if rst, ok := args["reset"].(bool); ok && rst {
			s.Bridge.ResetPerf(ses)
		}
		b, _ := json.Marshal(snap)
		return string(b)

	case "search_mobs":
		reg := s.Bridge.BestiaryForSession(ses)
		if reg == nil {
			return "error: mob registry unavailable"
		}
		limit := 30
		if lv, ok := args["limit"].(float64); ok && lv > 0 {
			limit = min(100, int(lv))
		}
		roomVnum, _ := args["room"].(string)
		area, _ := args["area"].(string)
		query, _ := args["query"].(string)
		tag, _ := args["tag"].(string)
		var mobs []bestiary.Mob
		switch {
		case strings.TrimSpace(roomVnum) != "":
			mobs = reg.InRoom(roomVnum)
			if len(mobs) > limit {
				mobs = mobs[:limit]
			}
		case strings.TrimSpace(area) != "":
			mobs = reg.InArea(area, limit)
		default:
			mobs = reg.Search(query, tag, limit)
		}
		b, _ := json.Marshal(map[string]any{
			"mud":   reg.MUD(),
			"total": reg.Count(),
			"count": len(mobs),
			"mobs":  mobs,
		})
		return string(b)

	case "get_mob":
		reg := s.Bridge.BestiaryForSession(ses)
		if reg == nil {
			return "error: mob registry unavailable"
		}
		mobName, _ := args["name"].(string)
		m, ok := reg.Get(mobName)
		if !ok {
			return fmt.Sprintf("error: mob %q not found in %s registry", mobName, reg.MUD())
		}
		b, _ := json.Marshal(m)
		return string(b)

	case "get_session_state":
		v := s.Bridge.SessionVitals(ses)
		out := map[string]any{
			"session":   ses,
			"connected": s.Bridge.SessionConnected(ses),
			"autonomy":  s.Guardrails.Mode(ses),
			"vitals":    v,
		}
		b, _ := json.Marshal(out)
		return string(b)

	case "get_recent_logs":
		limit := 30
		if lv, ok := args["limit"].(float64); ok && lv > 0 {
			limit = min(80, int(lv))
		}
		lines := s.Bridge.SessionRecentLines(ses, limit)
		return strings.Join(lines, "\n")

	case "search_logs":
		q, _ := args["query"].(string)
		limit := 20
		if lv, ok := args["limit"].(float64); ok && lv > 0 {
			limit = min(50, int(lv))
		}
		lines, err := s.Bridge.SearchLogs(ctx, ses, q, limit)
		if err != nil {
			return "error: " + err.Error()
		}
		return strings.Join(lines, "\n")

	case "find_path":
		dest, _ := args["destination"].(string)
		w := s.Bridge.WorldForSession(ses)
		if w == nil {
			return "error: atlas unavailable"
		}
		v := s.Bridge.SessionVitals(ses)
		destVnum, ok := w.ResolveDestination(dest)
		if !ok {
			return fmt.Sprintf("error: destination %q not found in atlas", dest)
		}
		path, found := w.FindPath(v.RoomVnum, destVnum, atlas.PathOptions{CharLevel: v.Level})
		if !found {
			return fmt.Sprintf("no path from %s to %s", v.RoomVnum, destVnum)
		}
		b, _ := json.Marshal(map[string]any{
			"from":       v.RoomVnum,
			"to":         destVnum,
			"room_name":  path.Destination.Name,
			"steps":      len(path.Steps),
			"cost":       path.TotalCost,
			"simplified": path.Simplified(),
		})
		return string(b)

	case "send_command":
		cmd, _ := args["command"].(string)
		return s.guardedAction(ses, actor, "command", cmd, fmt.Sprintf("[%s] send %q", ses, cmd), func() error {
			return s.Bridge.ExecuteCommand(ses, cmd)
		})

	case "queue_command":
		cmd, _ := args["command"].(string)
		q, _ := args["queue"].(string)
		if q == "" {
			q = "any"
		}
		return s.guardedAction(ses, actor, "queue", cmd, fmt.Sprintf("[%s] queue(%s) %q", ses, q, cmd), func() error {
			_, err := s.Bridge.QueueCommand(ses, q, cmd)
			return err
		})

	default:
		return fmt.Sprintf("error: unknown tool %q", name)
	}
}

func (s *Service) guardedAction(session, actor, kind, payload, summary string, execFn func() error) string {
	dec, reason := s.Guardrails.Evaluate(session, actor, kind, payload)
	switch dec {
	case DecisionDeny:
		s.Guardrails.RecordAudit(session, actor, kind, payload, "denied:"+reason)
		return "DENIED: " + reason
	case DecisionConfirm:
		id := s.Guardrails.EnqueueConfirmation(PendingAction{
			Session: session,
			Actor:   actor,
			Kind:    kind,
			Payload: payload,
			Summary: summary,
			Execute: execFn,
		})
		s.Bridge.OutputClient(session, fmt.Sprintf("# [AI Confirm %s] %s — run `#ai approve` or `#ai deny`", id, summary))
		return fmt.Sprintf("PENDING_CONFIRMATION (%s): awaiting user approval", id)
	case DecisionAllow:
		if err := execFn(); err != nil {
			s.Guardrails.RecordAudit(session, actor, kind, payload, "error:"+err.Error())
			return "ERROR: " + err.Error()
		}
		s.Guardrails.RecordAudit(session, actor, kind, payload, "executed")
		return "EXECUTED: " + payload
	default:
		return "DENIED"
	}
}

// Chat sends a Copilot prompt with live session context and supports up to 4 tool-call rounds.
func (s *Service) Chat(ctx context.Context, session, userPrompt string, onDelta func(string)) (string, error) {
	prov, err := s.Router.For(TaskChat)
	if err != nil {
		return "", err
	}
	s.appendDrawer(session, "user", userPrompt)

	systemPrompt := s.buildContextPrompt(session)

	s.mu.Lock()
	msgs := append([]Message(nil), s.history[session]...)
	s.mu.Unlock()
	msgs = append(msgs, Message{Role: RoleUser, Content: userPrompt})

	tools := s.StandardTools()
	var finalReply string

	for round := 0; round < 4; round++ {
		resp, err := prov.Complete(ctx, ChatRequest{
			System:    systemPrompt,
			Messages:  msgs,
			Tools:     tools,
			MaxTokens: 1024,
			OnDelta:   onDelta,
		})
		if err != nil {
			return "", err
		}

		msgs = append(msgs, Message{
			Role:      RoleAssistant,
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})
		finalReply = resp.Content

		if len(resp.ToolCalls) == 0 {
			break
		}
		for _, tc := range resp.ToolCalls {
			result := s.ExecuteTool(ctx, session, "copilot", tc.Name, tc.Arguments)
			msgs = append(msgs, Message{
				Role:       RoleTool,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    result,
			})
		}
	}

	// Keep bounded chat history per session.
	if len(msgs) > 20 {
		msgs = msgs[len(msgs)-20:]
	}
	s.mu.Lock()
	s.history[session] = msgs
	s.mu.Unlock()

	if finalReply != "" {
		s.appendDrawer(session, "assistant", finalReply)
	}
	return finalReply, nil
}

// Digest summarizes recent comms or combat/session logs using the fast digest_model.
func (s *Service) Digest(ctx context.Context, session, kind string) (string, error) {
	prov, err := s.Router.For(TaskDigest)
	if err != nil {
		return "", err
	}
	var lines []string
	switch strings.ToLower(kind) {
	case "comms", "tells", "chat":
		lines = s.Bridge.SessionCommsLines(session, 50)
		if len(lines) == 0 {
			lines = s.Bridge.SessionRecentLines(session, 60)
		}
	default:
		lines = s.Bridge.SessionRecentLines(session, 80)
	}
	if len(lines) == 0 {
		return "(nothing to summarize yet)", nil
	}

	resp, err := prov.Complete(ctx, ChatRequest{
		System: "You are a concise MUD assistant. Summarize the key events, tells, quest clues, or combat takeaways in 3-5 short bullet points.",
		Messages: []Message{{
			Role:    RoleUser,
			Content: fmt.Sprintf("Digest (%s) for session %s:\n\n%s", kind, session, strings.Join(lines, "\n")),
		}},
		MaxTokens: 400,
	})
	if err != nil {
		return "", err
	}
	s.appendDrawer(session, "digest", resp.Content)
	return resp.Content, nil
}

// AuthorLua generates a sandboxed Abacura Lua script from plain English, validates its syntax,
// and installs/hot-loads it according to the session's Autonomy Policy.
func (s *Service) AuthorLua(ctx context.Context, session, scriptName, description string) (code string, status string, err error) {
	prov, err := s.Router.For(TaskAuthor)
	if err != nil {
		return "", "", err
	}
	if scriptName == "" {
		scriptName = fmt.Sprintf("ai_%d.lua", time.Now().Unix())
	}
	if !strings.HasSuffix(scriptName, ".lua") {
		scriptName += ".lua"
	}

	sys := `You write clean, sandboxed Lua scripts for the Abacura Go MUD client.
Available globals ONLY (no os/io):
  send(cmd), input(line), output(msg)
  on_action(regex_pattern, function(m, ctx) ... end, { name="...", priority=10, color=false })
  on_event(event_type, function(payload) ... end)
  on_alias(name, expansion_or_fn), on_command(name, fn, desc)
  every(seconds, fn, name), after(seconds, fn, name)
  queue.add(cmd, { q="nco|heal|combat|any|move", dur=1.0, exclusive=true }), queue.flush(q)
  state.get(key), state.set(key, val)
  session.name, session.connected(), session.gmcp(pkg), session.msdp(var)
  sessions.list(), sessions.send(name, cmd)
Return ONLY valid Lua code (inside a single lua code block or raw Lua).`

	resp, err := prov.Complete(ctx, ChatRequest{
		System: sys,
		Messages: []Message{{
			Role:    RoleUser,
			Content: "Write an Abacura Lua script for: " + description,
		}},
		MaxTokens: 1200,
	})
	if err != nil {
		return "", "", err
	}

	code = extractLuaCode(resp.Content)
	if err := lua.ValidateSyntax(code); err != nil {
		return code, "syntax_error", fmt.Errorf("generated Lua failed syntax check: %w", err)
	}

	// Route script installation through guardrails!
	installFn := func() error {
		savedPath, err := s.Bridge.InstallLuaScript(session, scriptName, code)
		if err != nil {
			return err
		}
		s.Bridge.OutputClient(session, fmt.Sprintf("# [AI Author] Installed and hot-loaded %s", savedPath))
		return nil
	}

	status = s.guardedAction(session, "author", "lua_script", scriptName,
		fmt.Sprintf("[%s] install & hot-load Lua script %s (%d bytes)", session, scriptName, len(code)), installFn)

	s.appendDrawer(session, "assistant", fmt.Sprintf("Authored %s (%s):\n%s", scriptName, status, code))
	return code, status, nil
}

// StartAgent launches an autonomous/semi-autonomous background agent loop for a session.
func (s *Service) StartAgent(session, goal string, interval time.Duration) error {
	if interval <= 0 {
		interval = 8 * time.Second
	}
	if _, err := s.Router.For(TaskAgent); err != nil {
		return err
	}

	s.StopAgent(session)
	ctx, cancel := context.WithCancel(context.Background())

	s.mu.Lock()
	s.agents[session] = cancel
	s.mu.Unlock()

	s.appendDrawer(session, "system", fmt.Sprintf("Agent started (goal: %s, mode=%s)", goal, s.Guardrails.Mode(session)))

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		step := func() {
			if ctx.Err() != nil {
				return
			}
			prov, err := s.Router.For(TaskAgent)
			if err != nil {
				return
			}
			stepCtx, stepCancel := context.WithTimeout(ctx, 20*time.Second)
			defer stepCancel()

			msgs := []Message{{
				Role:    RoleUser,
				Content: fmt.Sprintf("Goal: %s\nInspect current state and take at most 1-2 safe actions if needed, or reply NOOP if nothing is required.", goal),
			}}
			resp, err := prov.Complete(stepCtx, ChatRequest{
				System:    s.buildContextPrompt(session),
				Messages:  msgs,
				Tools:     s.StandardTools(),
				MaxTokens: 512,
			})
			if err != nil {
				return
			}
			for _, tc := range resp.ToolCalls {
				res := s.ExecuteTool(stepCtx, session, "agent", tc.Name, tc.Arguments)
				s.appendDrawer(session, "system", fmt.Sprintf("[agent:%s] %s -> %s", session, tc.Name, res))
			}
			if resp.Content != "" && !strings.EqualFold(strings.TrimSpace(resp.Content), "NOOP") {
				s.appendDrawer(session, "assistant", "[agent] "+resp.Content)
			}
		}

		step()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				step()
			}
		}
	}()
	return nil
}

// StopAgent stops the autonomous agent loop on session.
func (s *Service) StopAgent(session string) bool {
	s.mu.Lock()
	cancel, ok := s.agents[session]
	delete(s.agents, session)
	s.mu.Unlock()
	if ok && cancel != nil {
		cancel()
		s.appendDrawer(session, "system", "Agent stopped.")
		return true
	}
	return false
}

// StopAllAgents halts all running agent loops immediately (invoked by Ctrl+X kill-switch).
func (s *Service) StopAllAgents() int {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.agents))
	for name, c := range s.agents {
		cancels = append(cancels, c)
		delete(s.agents, name)
	}
	s.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return len(cancels)
}

func (s *Service) buildContextPrompt(session string) string {
	v := s.Bridge.SessionVitals(session)
	recent := s.Bridge.SessionRecentLines(session, 25)
	var b strings.Builder
	b.WriteString("You are Abacura Copilot, an expert assistant embedded in a multi-session MUD client.\n")
	fmt.Fprintf(&b, "Active session: %s | Connected: %v | Autonomy mode: %s\n", session, s.Bridge.SessionConnected(session), s.Guardrails.Mode(session))
	fmt.Fprintf(&b, "Vitals: Name=%s Class=%s Lvl=%d HP=%d/%d MP=%d/%d SP=%d/%d Combat=%v(%s)\n",
		v.Name, v.Class, v.Level, v.HP, v.HPMax, v.MP, v.MPMax, v.SP, v.SPMax, v.InCombat, v.Opponent)
	fmt.Fprintf(&b, "Location: %s [%s] (%s)\n", v.RoomName, v.RoomVnum, v.AreaName)
	fmt.Fprintf(&b, "All sessions: %s\n", strings.Join(s.Bridge.SessionNames(), ", "))
	if len(recent) > 0 {
		b.WriteString("\nRecent MUD output:\n")
		b.WriteString(strings.Join(recent, "\n"))
	}
	return b.String()
}

func extractLuaCode(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return s
}

// SaveScriptToDisk writes an authored Lua script cleanly inside scriptDir.
func SaveScriptToDisk(scriptDir, scriptName, code string) (string, error) {
	if scriptDir == "" {
		return "", fmt.Errorf("no script directory configured")
	}
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		return "", err
	}
	cleanName := filepath.Base(scriptName)
	fullPath := filepath.Join(scriptDir, cleanName)
	if err := os.WriteFile(fullPath, []byte(code+"\n"), 0o644); err != nil {
		return "", err
	}
	return fullPath, nil
}

// Keep automation referenced for callers that use Task constants cleanly.
var _ = automation.DefaultQueuePriority
