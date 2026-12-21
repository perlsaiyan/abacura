package automation

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	speedwalkRe     = regexp.MustCompile(`^(\d*[neswud])+$`)
	speedwalkStepRe = regexp.MustCompile(`(\d*)([neswud])`)
)

// SplitInput splits a user command line on unescaped ';' characters.
// Backslash escapes the following character (e.g., `\;` stays literal `;`).
func SplitInput(line string) []string {
	var parts []string
	var buf strings.Builder
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && i+1 < len(line) {
			i++
			buf.WriteByte(line[i])
			continue
		}
		if ch == ';' {
			parts = append(parts, buf.String())
			buf.Reset()
			continue
		}
		buf.WriteByte(ch)
	}
	if buf.Len() > 0 || len(parts) == 0 {
		parts = append(parts, buf.String())
	}
	return parts
}

// ExpandSpeedwalk expands Tintin/Abacura speedwalk strings like "3n2eu" into individual steps.
// Returns (steps, true) if s is a valid speedwalk expression.
func ExpandSpeedwalk(s string) ([]string, bool) {
	if s == "" || !speedwalkRe.MatchString(s) {
		return nil, false
	}
	// Single direction like "n" shouldn't expand differently, but matches speedwalk cleanly.
	matches := speedwalkStepRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return nil, false
	}
	var steps []string
	for _, m := range matches {
		count := 1
		if m[1] != "" {
			n, err := strconv.Atoi(m[1])
			if err != nil || n <= 0 || n > 200 {
				return nil, false
			}
			count = n
		}
		for i := 0; i < count; i++ {
			steps = append(steps, m[2])
		}
	}
	return steps, true
}

// Alias maps a short command keyword to an expansion string or dynamic Lua/Go callback.
type Alias struct {
	Name        string
	Expansion   string // Supports $0 (all args), $1..$9 positional args
	Source      string
	Description string
	Callback    func(args string) error
}

// AliasManager manages session aliases safely.
type AliasManager struct {
	mu      sync.RWMutex
	aliases map[string]*Alias
}

func NewAliasManager() *AliasManager {
	return &AliasManager{
		aliases: make(map[string]*Alias),
	}
}

func (am *AliasManager) Set(a *Alias) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.aliases[strings.ToLower(a.Name)] = a
}

func (am *AliasManager) Remove(name string) bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	key := strings.ToLower(name)
	if _, ok := am.aliases[key]; !ok {
		return false
	}
	delete(am.aliases, key)
	return true
}

func (am *AliasManager) RemoveBySource(source string) int {
	am.mu.Lock()
	defer am.mu.Unlock()
	removed := 0
	for k, a := range am.aliases {
		if a.Source == source {
			delete(am.aliases, k)
			removed++
		}
	}
	return removed
}

func (am *AliasManager) List() []*Alias {
	am.mu.RLock()
	defer am.mu.RUnlock()
	out := make([]*Alias, 0, len(am.aliases))
	for _, a := range am.aliases {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Resolve checks whether cmd matches a registered alias.
// If it has a Callback, it invokes it and returns ("", true, err).
// If it has an Expansion string, it expands $0/$1..$9 and returns (expanded, true, nil).
func (am *AliasManager) Resolve(cmd, rest string) (string, bool, error) {
	am.mu.RLock()
	a, ok := am.aliases[strings.ToLower(cmd)]
	am.mu.RUnlock()
	if !ok {
		return "", false, nil
	}
	if a.Callback != nil {
		return "", true, a.Callback(rest)
	}
	return expandAliasTemplate(a.Expansion, rest), true, nil
}

func expandAliasTemplate(tmpl, rest string) string {
	if !strings.Contains(tmpl, "$") {
		if rest == "" {
			return tmpl
		}
		return tmpl + " " + rest
	}
	fields := strings.Fields(rest)
	out := strings.ReplaceAll(tmpl, "$0", rest)
	for i := 9; i >= 1; i-- {
		placeholder := fmt.Sprintf("$%d", i)
		val := ""
		if i-1 < len(fields) {
			val = fields[i-1]
		}
		out = strings.ReplaceAll(out, placeholder, val)
	}
	return strings.TrimSpace(out)
}

// Command represents a client-side `#command`.
type Command struct {
	Name        string
	Description string
	Usage       string
	Source      string
	Handler     func(args string) error
}

// CommandRegistry dispatches `#command` invocations.
type CommandRegistry struct {
	mu       sync.RWMutex
	commands map[string]*Command
}

func NewCommandRegistry() *CommandRegistry {
	return &CommandRegistry{commands: make(map[string]*Command)}
}

func (cr *CommandRegistry) Register(cmd *Command) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.commands[strings.ToLower(cmd.Name)] = cmd
}

func (cr *CommandRegistry) Unregister(name string) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	delete(cr.commands, strings.ToLower(name))
}

func (cr *CommandRegistry) RemoveBySource(source string) int {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	removed := 0
	for k, c := range cr.commands {
		if c.Source == source {
			delete(cr.commands, k)
			removed++
		}
	}
	return removed
}

func (cr *CommandRegistry) List() []*Command {
	cr.mu.RLock()
	defer cr.mu.RUnlock()
	out := make([]*Command, 0, len(cr.commands))
	for _, c := range cr.commands {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Execute parses and executes a command string (without the leading command char).
func (cr *CommandRegistry) Execute(line string) (bool, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false, nil
	}

	// Special case: leading "#" (from "## <lua expr>") dispatches to the "#" command.
	var name, rest string
	if strings.HasPrefix(trimmed, "#") {
		name = "#"
		rest = strings.TrimSpace(trimmed[1:])
	} else {
		var found bool
		name, rest, found = strings.Cut(trimmed, " ")
		if !found {
			rest = ""
		} else {
			rest = strings.TrimSpace(rest)
		}
	}

	cr.mu.RLock()
	cmd, ok := cr.commands[strings.ToLower(name)]
	cr.mu.RUnlock()
	if !ok {
		return false, nil
	}
	return true, cmd.Handler(rest)
}
