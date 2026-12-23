package automation

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// LineContext is passed to triggers and allows gagging or rewriting a line.
type LineContext struct {
	Raw      string
	Stripped string
	Gag      bool
}

// Trigger represents a compiled RE2 action registered by Go code or Lua scripts.
type Trigger struct {
	ID         string
	Name       string
	Source     string // e.g., script filename or plugin name for hot-reload cleanup
	Pattern    string
	Color      bool // match against Raw ANSI instead of Stripped text
	Priority   int  // lower runs first
	Enabled    bool
	re         *regexp.Regexp
	quickCheck string
	Callback   func(ctx *LineContext, matches []string)
}

// TriggerManager stores and runs priority-ordered triggers safely across goroutines.
// Process() reads an immutable copy-on-write snapshot atomically (lock-free, zero-alloc).
type TriggerManager struct {
	mu       sync.Mutex
	triggers []*Trigger
	snap     atomic.Pointer[[]*Trigger]
	nextID   int
}

func NewTriggerManager() *TriggerManager {
	tm := &TriggerManager{}
	empty := make([]*Trigger, 0)
	tm.snap.Store(&empty)
	return tm
}

func (tm *TriggerManager) publishLocked() {
	cp := make([]*Trigger, len(tm.triggers))
	copy(cp, tm.triggers)
	tm.snap.Store(&cp)
}

// Add compiles and registers a trigger, keeping triggers sorted by Priority (ascending).
func (tm *TriggerManager) Add(t *Trigger) (string, error) {
	if t.Pattern == "" {
		return "", fmt.Errorf("trigger pattern cannot be empty")
	}
	re, err := regexp.Compile(t.Pattern)
	if err != nil {
		return "", fmt.Errorf("compile trigger %q: %w", t.Pattern, err)
	}
	t.re = re
	t.quickCheck = extractLiteralPrefix(t.Pattern)
	t.Enabled = true

	tm.mu.Lock()
	defer tm.mu.Unlock()

	if t.ID == "" {
		tm.nextID++
		t.ID = fmt.Sprintf("trg-%d", tm.nextID)
	}
	if t.Name != "" {
		// Replace existing trigger with same name.
		filtered := tm.triggers[:0]
		for _, existing := range tm.triggers {
			if existing.Name != t.Name {
				filtered = append(filtered, existing)
			}
		}
		tm.triggers = filtered
	}
	tm.triggers = append(tm.triggers, t)
	sort.SliceStable(tm.triggers, func(i, j int) bool {
		return tm.triggers[i].Priority < tm.triggers[j].Priority
	})
	tm.publishLocked()
	return t.ID, nil
}

// Remove deletes a trigger by ID or Name.
func (tm *TriggerManager) Remove(idOrName string) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for i, t := range tm.triggers {
		if t.ID == idOrName || (t.Name != "" && t.Name == idOrName) {
			tm.triggers = append(tm.triggers[:i], tm.triggers[i+1:]...)
			tm.publishLocked()
			return true
		}
	}
	return false
}

// RemoveBySource removes all triggers registered by a specific source (e.g., on Lua hot-reload).
func (tm *TriggerManager) RemoveBySource(source string) int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	removed := 0
	kept := tm.triggers[:0]
	for _, t := range tm.triggers {
		if t.Source == source {
			removed++
			continue
		}
		kept = append(kept, t)
	}
	tm.triggers = kept
	if removed > 0 {
		tm.publishLocked()
	}
	return removed
}

// List returns a snapshot of registered triggers.
func (tm *TriggerManager) List() []*Trigger {
	ptr := tm.snap.Load()
	if ptr == nil {
		return nil
	}
	src := *ptr
	out := make([]*Trigger, len(src))
	copy(out, src)
	return out
}

// Process runs all enabled triggers against ctx in strict priority order.
// Reads an immutable copy-on-write slice atomically (lock-free and zero-allocation
// on the hot path) so callbacks may freely add or remove triggers without deadlocking.
func (tm *TriggerManager) Process(ctx *LineContext) int {
	ptr := tm.snap.Load()
	if ptr == nil {
		return 0
	}
	snapshot := *ptr

	matched := 0
	for _, t := range snapshot {
		if !t.Enabled || t.Callback == nil {
			continue
		}
		target := ctx.Stripped
		if t.Color {
			target = ctx.Raw
		}
		if t.quickCheck != "" && !strings.Contains(target, t.quickCheck) {
			continue
		}
		groups := t.re.FindStringSubmatch(target)
		if groups == nil {
			continue
		}
		matched++
		t.Callback(ctx, groups)
	}
	return matched
}

// extractLiteralPrefix finds a safe literal substring that must appear for the regex to match.
// If the top-level pattern contains alternation '|', it returns "" to avoid false negatives.
func extractLiteralPrefix(pattern string) string {
	// Skip alternation or case-insensitive inline flags to stay 100% sound.
	if strings.Contains(pattern, "|") || strings.HasPrefix(pattern, "(?") {
		return ""
	}
	p := strings.TrimPrefix(pattern, "^")
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch == '\\' && i+1 < len(p) {
			next := p[i+1]
			switch next {
			case 'd', 'D', 'w', 'W', 's', 'S', 'b', 'B', 'A', 'z', 'Z', 'p', 'P':
				goto done
			default:
				b.WriteByte(next)
				i++
				continue
			}
		}
		switch ch {
		case '(', '[', '{', '*', '+', '?', '.', '$':
			// If the next char is '*' or '?', the preceding literal char might be optional!
			if ch == '*' || ch == '?' {
				s := b.String()
				if len(s) > 0 {
					return s[:len(s)-1]
				}
				return ""
			}
			goto done
		default:
			b.WriteByte(ch)
		}
	}
done:
	s := b.String()
	if len(s) >= 4 {
		return s
	}
	return ""
}
