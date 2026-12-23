package ai

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
)

// Decision indicates whether an AI/MCP action is allowed immediately, requires confirmation, or is denied.
type Decision int

const (
	DecisionAllow Decision = iota
	DecisionConfirm
	DecisionDeny
)

// PendingAction represents a queued command or Lua script awaiting user [Y]/[N] approval.
type PendingAction struct {
	ID        string
	Session   string
	Actor     string // "copilot", "agent", "mcp", "author"
	Kind      string // "command", "queue", "lua_script"
	Payload   string
	Summary   string
	CreatedAt time.Time
	Execute   func() error `json:"-"`
}

type sessionPolicy struct {
	mode          config.AutonomyMode
	ratePerSec    float64
	tokens        float64
	lastRefill    time.Time
	blockedPrefix []string
}

var defaultBlockedPrefixes = []string{
	"delete",
	"quit",
	"drop all",
	"sac all",
	"sacrifice all",
}

// Guardrails enforces per-session autonomy modes, rate limits, denylists,
// confirmation prompts, SQLite audit logging, and the global Ctrl+X kill-switch.
type Guardrails struct {
	mu          sync.Mutex
	db          *sql.DB
	policies    map[string]*sessionPolicy
	pending     []*PendingAction
	nextID      atomic.Uint64
	onPending   func([]PendingAction)
	onKillHooks []func()
}

func NewGuardrails(db *sql.DB, onPending func([]PendingAction)) *Guardrails {
	return &Guardrails{
		db:        db,
		policies:  make(map[string]*sessionPolicy),
		onPending: onPending,
	}
}

// RegisterKillHook registers a callback invoked during the global Ctrl+X kill-switch.
func (g *Guardrails) RegisterKillHook(fn func()) {
	g.mu.Lock()
	g.onKillHooks = append(g.onKillHooks, fn)
	g.mu.Unlock()
}

// ConfigureSession initializes or updates autonomy rules for a session.
func (g *Guardrails) ConfigureSession(session string, mode config.AutonomyMode, ratePerSec float64, blocked []string) {
	if mode == "" {
		mode = config.AutonomyReadOnly
	}
	if ratePerSec <= 0 {
		ratePerSec = 5.0
	}
	merged := append([]string(nil), defaultBlockedPrefixes...)
	for _, b := range blocked {
		if t := strings.ToLower(strings.TrimSpace(b)); t != "" {
			merged = append(merged, t)
		}
	}

	g.mu.Lock()
	g.policies[session] = &sessionPolicy{
		mode:          mode,
		ratePerSec:    ratePerSec,
		tokens:        ratePerSec,
		lastRefill:    time.Now(),
		blockedPrefix: merged,
	}
	g.mu.Unlock()
}

// Mode returns the current autonomy mode for session.
func (g *Guardrails) Mode(session string) config.AutonomyMode {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p, ok := g.policies[session]; ok {
		return p.mode
	}
	return config.AutonomyReadOnly
}

// SetMode changes the live autonomy mode for session.
func (g *Guardrails) SetMode(session string, mode config.AutonomyMode) {
	g.mu.Lock()
	p, ok := g.policies[session]
	if !ok {
		p = &sessionPolicy{
			ratePerSec:    5.0,
			tokens:        5.0,
			lastRefill:    time.Now(),
			blockedPrefix: append([]string(nil), defaultBlockedPrefixes...),
		}
		g.policies[session] = p
	}
	p.mode = mode
	g.mu.Unlock()
	g.RecordAudit(session, "user", "set_mode", string(mode), "executed")
}

// Evaluate checks whether an action is allowed, needs confirmation, or is denied.
func (g *Guardrails) Evaluate(session, actor, kind, payload string) (Decision, string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	p, ok := g.policies[session]
	if !ok {
		p = &sessionPolicy{
			mode:          config.AutonomyReadOnly,
			ratePerSec:    5.0,
			tokens:        5.0,
			lastRefill:    time.Now(),
			blockedPrefix: append([]string(nil), defaultBlockedPrefixes...),
		}
		g.policies[session] = p
	}

	// Denylist always applies to command/queue execution regardless of autonomy mode!
	if kind == "command" || kind == "queue" {
		lower := strings.ToLower(strings.TrimSpace(payload))
		for _, bad := range p.blockedPrefix {
			if lower == bad || strings.HasPrefix(lower, bad+" ") {
				return DecisionDeny, fmt.Sprintf("command %q blocked by safety denylist", payload)
			}
		}
	}

	switch p.mode {
	case config.AutonomyReadOnly:
		return DecisionDeny, fmt.Sprintf("session %q is in read-only mode (use #ai mode confirm|autonomous)", session)

	case config.AutonomyConfirm:
		return DecisionConfirm, "awaiting user confirmation"

	case config.AutonomyAutonomous:
		// Token bucket rate limiter.
		now := time.Now()
		elapsed := now.Sub(p.lastRefill).Seconds()
		p.lastRefill = now
		p.tokens += elapsed * p.ratePerSec
		if p.tokens > p.ratePerSec*2 {
			p.tokens = p.ratePerSec * 2
		}
		if p.tokens < 1.0 {
			return DecisionDeny, fmt.Sprintf("rate limit exceeded (%.1f/sec) on session %q", p.ratePerSec, session)
		}
		p.tokens -= 1.0
		return DecisionAllow, ""

	default:
		return DecisionDeny, "unknown autonomy mode"
	}
}

// EnqueueConfirmation queues an action awaiting inline TUI approval.
func (g *Guardrails) EnqueueConfirmation(action PendingAction) string {
	action.ID = fmt.Sprintf("act-%d", g.nextID.Add(1))
	action.CreatedAt = time.Now()

	g.mu.Lock()
	g.pending = append(g.pending, &action)
	snap := g.pendingSnapshotLocked()
	cb := g.onPending
	g.mu.Unlock()

	g.RecordAudit(action.Session, action.Actor, action.Kind, action.Payload, "pending")
	if cb != nil {
		cb(snap)
	}
	return action.ID
}

// Pending returns all actions currently awaiting approval.
func (g *Guardrails) Pending() []PendingAction {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pendingSnapshotLocked()
}

// Approve executes the pending action (or the oldest pending action if id == "").
func (g *Guardrails) Approve(id string) (PendingAction, error) {
	act, ok := g.popPending(id)
	if !ok {
		return PendingAction{}, fmt.Errorf("no pending AI action found")
	}
	if act.Execute != nil {
		if err := act.Execute(); err != nil {
			g.RecordAudit(act.Session, act.Actor, act.Kind, act.Payload, "error:"+err.Error())
			return act, err
		}
	}
	g.RecordAudit(act.Session, act.Actor, act.Kind, act.Payload, "approved")
	return act, nil
}

// Deny rejects and discards a pending action (or the oldest if id == "").
func (g *Guardrails) Deny(id string) (PendingAction, bool) {
	act, ok := g.popPending(id)
	if !ok {
		return PendingAction{}, false
	}
	g.RecordAudit(act.Session, act.Actor, act.Kind, act.Payload, "denied")
	return act, true
}

func (g *Guardrails) popPending(id string) (PendingAction, bool) {
	g.mu.Lock()
	if len(g.pending) == 0 {
		g.mu.Unlock()
		return PendingAction{}, false
	}
	idx := 0
	if id != "" {
		idx = -1
		for i, a := range g.pending {
			if a.ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			g.mu.Unlock()
			return PendingAction{}, false
		}
	}
	act := *g.pending[idx]
	g.pending = append(g.pending[:idx], g.pending[idx+1:]...)
	snap := g.pendingSnapshotLocked()
	cb := g.onPending
	g.mu.Unlock()

	if cb != nil {
		cb(snap)
	}
	return act, true
}

// KillAll executes the global Ctrl+X panic kill-switch:
// drops every session back to read-only, clears pending confirmations, and invokes all kill hooks.
func (g *Guardrails) KillAll() int {
	g.mu.Lock()
	for name, p := range g.policies {
		p.mode = config.AutonomyReadOnly
		_ = name
	}
	dropped := len(g.pending)
	g.pending = nil
	hooks := append([]func(){}, g.onKillHooks...)
	cb := g.onPending
	g.mu.Unlock()

	for _, fn := range hooks {
		fn()
	}
	g.RecordAudit("*", "kill-switch", "kill_all", fmt.Sprintf("dropped=%d", dropped), "killed")
	if cb != nil {
		cb(nil)
	}
	return dropped
}

// RecordAudit persists an AI/MCP event to SQLite `ai_audit` when a DB is attached.
func (g *Guardrails) RecordAudit(session, actor, action, payload, status string) {
	if g.db == nil {
		return
	}
	_, _ = g.db.Exec(`
		INSERT INTO ai_audit(ts_ns, session, actor, action, payload, status)
		VALUES (?, ?, ?, ?, ?, ?)
	`, time.Now().UnixNano(), session, actor, action, payload, status)
}

func (g *Guardrails) pendingSnapshotLocked() []PendingAction {
	out := make([]PendingAction, len(g.pending))
	for i, a := range g.pending {
		out[i] = *a
	}
	return out
}
