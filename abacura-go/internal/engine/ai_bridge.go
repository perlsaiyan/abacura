package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

type managerAIBridge struct {
	mgr *Manager
}

func (b *managerAIBridge) SessionNames() []string { return b.mgr.SessionNames() }

func (b *managerAIBridge) SessionExists(name string) bool {
	_, ok := b.mgr.Session(name)
	return ok
}

func (b *managerAIBridge) SessionConnected(name string) bool {
	if s, ok := b.mgr.Session(name); ok {
		return s.IsConnected()
	}
	return false
}

func (b *managerAIBridge) SessionVitals(name string) mud.GenericVitals {
	if s, ok := b.mgr.Session(name); ok {
		return s.Vitals()
	}
	return mud.GenericVitals{}
}

func (b *managerAIBridge) SessionGMCP(name string) map[string]any {
	if s, ok := b.mgr.Session(name); ok {
		return s.GMCP.Snapshot()
	}
	return nil
}

func (b *managerAIBridge) SessionItems(name, location string) []map[string]any {
	if s, ok := b.mgr.Session(name); ok {
		return s.GMCP.Items(location)
	}
	return nil
}

func (b *managerAIBridge) SessionMSDP(name string) map[string]any {
	if s, ok := b.mgr.Session(name); ok {
		return s.MSDP.Snapshot()
	}
	return nil
}

func (b *managerAIBridge) SessionRecentLines(name string, limit int) []string {
	s, ok := b.mgr.Session(name)
	if !ok {
		return nil
	}
	snap := s.ScrollbackSnapshot()
	if limit > 0 && len(snap) > limit {
		snap = snap[len(snap)-limit:]
	}
	out := make([]string, len(snap))
	for i, l := range snap {
		out[i] = l.Stripped
	}
	return out
}

func (b *managerAIBridge) SessionCommsLines(name string, limit int) []string {
	s, ok := b.mgr.Session(name)
	if !ok {
		return nil
	}
	snap := s.CommsSnapshot()
	if limit > 0 && len(snap) > limit {
		snap = snap[len(snap)-limit:]
	}
	out := make([]string, len(snap))
	for i, l := range snap {
		out[i] = l.Stripped
	}
	return out
}

func (b *managerAIBridge) PerfSnapshot(session string) perf.PerfSnapshot {
	if b.mgr.Perf == nil {
		return perf.PerfSnapshot{}
	}
	return b.mgr.Perf.Snapshot(session)
}

func (b *managerAIBridge) ResetPerf(session string) {
	if b.mgr.Perf != nil {
		b.mgr.Perf.Reset(session)
	}
}

func (b *managerAIBridge) SearchLogs(ctx context.Context, session, query string, limit int) ([]string, error) {
	if b.mgr.Store == nil {
		return nil, fmt.Errorf("storage not enabled")
	}
	b.mgr.Store.Flush()
	entries, err := b.mgr.Store.SearchLogs(ctx, session, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = fmt.Sprintf("[%s] %s", e.Timestamp.Format("15:04:05"), e.Stripped)
	}
	return out, nil
}

func (b *managerAIBridge) WorldForSession(name string) *atlas.World {
	if s, ok := b.mgr.Session(name); ok {
		return s.World()
	}
	return nil
}

func (b *managerAIBridge) BestiaryForSession(name string) *bestiary.Registry {
	if s, ok := b.mgr.Session(name); ok {
		return s.Bestiary()
	}
	return nil
}

func (b *managerAIBridge) ExecuteCommand(session, cmd string) error {
	s, ok := b.mgr.Session(session)
	if !ok {
		return fmt.Errorf("unknown session %q", session)
	}
	s.HandleInput(cmd)
	return nil
}

func (b *managerAIBridge) QueueCommand(session, queueName, cmd string) (uint64, error) {
	s, ok := b.mgr.Session(session)
	if !ok {
		return 0, fmt.Errorf("unknown session %q", session)
	}
	id := s.Queue.Add(automation.Task{
		Cmd:      cmd,
		Queue:    queueName,
		Duration: automation.DefaultTaskDuration,
		Tag:      "ai",
	})
	return id, nil
}

func (b *managerAIBridge) FlushAITasks(session string) int {
	if s, ok := b.mgr.Session(session); ok {
		return s.Queue.FlushByTag("ai")
	}
	return 0
}

func (b *managerAIBridge) InstallLuaScript(session, scriptName, code string) (string, error) {
	s, ok := b.mgr.Session(session)
	if !ok {
		return "", fmt.Errorf("unknown session %q", session)
	}
	dir := b.ScriptDir()
	if dir != "" {
		path, err := ai.SaveScriptToDisk(dir, scriptName, code)
		if err != nil {
			return "", err
		}
		if err := s.Lua.LoadFile(path); err != nil {
			return path, err
		}
		return path, nil
	}
	if err := s.Lua.LoadString("ai:"+scriptName, code); err != nil {
		return "", err
	}
	return "memory:" + scriptName, nil
}

func (b *managerAIBridge) OutputClient(session, text string) {
	if s, ok := b.mgr.Session(session); ok {
		s.OutputClient(text)
	}
}

func (b *managerAIBridge) ScriptDir() string {
	if len(b.mgr.Config.Global.ScriptDirs) > 0 {
		return b.mgr.Config.Global.ScriptDirs[0]
	}
	return ""
}

// KillAI triggers the global Ctrl+X panic kill-switch across all sessions.
func (m *Manager) KillAI() int {
	if m.AI == nil {
		return 0
	}
	dropped := m.AI.Guardrails.KillAll()
	if active := m.Active(); active != nil {
		active.OutputClient(fmt.Sprintf("# [KILL-SWITCH Ctrl+X] All AI agents stopped, AI queues flushed, %d pending action(s) cancelled, all sessions reset to read-only.", dropped))
	}
	return dropped
}

// registerAICommands wires `#ai` and `#image` on a session.
func (s *Session) registerAICommands() {
	s.Commands.Register(&automation.Command{
		Name:        "ai",
		Description: "AI Copilot: #ai <prompt> | mode <read-only|confirm|autonomous> | digest [comms] | author <name> <desc> | agent start <goal>|stop | approve | deny | kill",
		Handler: func(args string) error {
			if s.Manager.AI == nil {
				return fmt.Errorf("AI service not initialized")
			}
			trimmed := strings.TrimSpace(args)
			if trimmed == "" {
				s.OutputClient(fmt.Sprintf("# AI mode=%s | pending=%d | usage: #ai <prompt> | mode | digest | author | agent | approve | deny | kill",
					s.Manager.AI.Guardrails.Mode(s.Name), len(s.Manager.AI.Guardrails.Pending())))
				return nil
			}

			sub, rest, _ := strings.Cut(trimmed, " ")
			rest = strings.TrimSpace(rest)

			switch strings.ToLower(sub) {
			case "status":
				provs := s.Manager.AI.Router.ProviderNames()
				provStr := "(none — set ANTHROPIC_API_KEY, GEMINI_API_KEY, OPENAI_API_KEY, or [ai.providers.*] in config.toml)"
				if len(provs) > 0 {
					provStr = strings.Join(provs, ", ")
				}
				s.OutputClient(fmt.Sprintf("# AI Status:\n  Session: %s | Mode: %s | Pending approvals: %d\n  Providers: %s",
					s.Name, s.Manager.AI.Guardrails.Mode(s.Name), len(s.Manager.AI.Guardrails.Pending()), provStr))
				return nil

			case "mode":
				mode := config.AutonomyMode(strings.ToLower(rest))
				switch mode {
				case config.AutonomyReadOnly, config.AutonomyConfirm, config.AutonomyAutonomous:
					s.Manager.AI.Guardrails.SetMode(s.Name, mode)
					s.OutputClient(fmt.Sprintf("# AI autonomy mode for %q set to %s.", s.Name, mode))
					s.Manager.emitUI(UIEvent{Kind: UIEventStateChange, Session: s.Name, Connected: s.IsConnected(), Vitals: s.Vitals()})
					return nil
				default:
					return fmt.Errorf("usage: #ai mode <read-only|confirm|autonomous>")
				}

			case "approve":
				act, err := s.Manager.AI.Guardrails.Approve(rest)
				if err != nil {
					return err
				}
				s.OutputClient(fmt.Sprintf("# [AI Approved %s] %s", act.ID, act.Summary))
				return nil

			case "deny":
				act, ok := s.Manager.AI.Guardrails.Deny(rest)
				if !ok {
					return fmt.Errorf("no pending AI action to deny")
				}
				s.OutputClient(fmt.Sprintf("# [AI Denied %s] %s", act.ID, act.Summary))
				return nil

			case "kill":
				s.Manager.KillAI()
				return nil

			case "digest":
				kind := rest
				if kind == "" {
					kind = "session"
				}
				s.OutputClient(fmt.Sprintf("# [AI Digest] Generating %s digest...", kind))
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
					defer cancel()
					summary, err := s.Manager.AI.Digest(ctx, s.Name, kind)
					if err != nil {
						s.OutputClient(fmt.Sprintf("# [AI Digest error] %v", err))
						return
					}
					s.OutputClient("# [AI Digest]\n" + summary)
				}()
				return nil

			case "author":
				scriptName, desc, ok := strings.Cut(rest, " ")
				if !ok {
					return fmt.Errorf("usage: #ai author <script_name.lua> <description>")
				}
				s.OutputClient(fmt.Sprintf("# [AI Author] Generating %s...", scriptName))
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
					defer cancel()
					code, status, err := s.Manager.AI.AuthorLua(ctx, s.Name, scriptName, strings.TrimSpace(desc))
					if err != nil {
						s.OutputClient(fmt.Sprintf("# [AI Author error] %v", err))
						return
					}
					s.OutputClient(fmt.Sprintf("# [AI Author %s] %s:\n%s", scriptName, status, code))
				}()
				return nil

			case "agent":
				action, goal, _ := strings.Cut(rest, " ")
				switch strings.ToLower(action) {
				case "start":
					if strings.TrimSpace(goal) == "" {
						return fmt.Errorf("usage: #ai agent start <goal>")
					}
					if err := s.Manager.AI.StartAgent(s.Name, strings.TrimSpace(goal), 8*time.Second); err != nil {
						return err
					}
					s.OutputClient(fmt.Sprintf("# [AI Agent] Started on %q (press Ctrl+X anytime to kill).", s.Name))
					return nil
				case "stop":
					if s.Manager.AI.StopAgent(s.Name) {
						s.OutputClient("# [AI Agent] Stopped.")
					} else {
						s.OutputClient("# [AI Agent] No active agent on this session.")
					}
					return nil
				default:
					return fmt.Errorf("usage: #ai agent <start <goal> | stop>")
				}

			default:
				// Treat full args as a Copilot chat prompt with live streaming deltas into the F5 AI drawer!
				s.OutputClient("# [AI Copilot] Thinking...")
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
					defer cancel()
					reply, err := s.Manager.AI.Chat(ctx, s.Name, trimmed, func(delta string) {
						s.Manager.emitUI(UIEvent{
							Kind:        UIEventAIStreamDelta,
							Session:     s.Name,
							StreamDelta: delta,
						})
					})
					s.Manager.emitUI(UIEvent{
						Kind:       UIEventAIStreamDelta,
						Session:    s.Name,
						StreamDone: true,
					})
					if err != nil {
						s.OutputClient(fmt.Sprintf("# [AI error] %v", err))
						return
					}
					if reply != "" {
						s.OutputClient("# [AI Copilot]\n" + reply)
					}
				}()
				return nil
			}
		},
	})

	s.Commands.Register(&automation.Command{
		Name:        "image",
		Description: "Display an image via Kitty/Sixel/HalfBlock graphics: #image <path|clear>",
		Handler: func(args string) error {
			path := strings.TrimSpace(args)
			if path == "" || strings.EqualFold(path, "clear") {
				s.Manager.emitUI(UIEvent{Kind: UIEventImage, Session: s.Name, ImagePath: ""})
				return nil
			}
			s.Manager.emitUI(UIEvent{Kind: UIEventImage, Session: s.Name, ImagePath: config.ExpandPath(path)})
			return nil
		},
	})
}
