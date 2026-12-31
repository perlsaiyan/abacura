package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/perlsaiyan/abacura/abacura-go/internal/telnet"
	"github.com/perlsaiyan/abacura/abacura-go/internal/version"
)

// DefaultGMCPPackages are requested during Core.Supports.Set unless overridden by config.
var DefaultGMCPPackages = []string{
	"Account 1",
	"Char 1",
	"Char.Items 1",
	"Char.Meta 1",
	"Char.Skills 1",
	"Comm.Channel 1",
	"Room 1",
	"Server 1",
}

// GMCPMessage represents a decoded GMCP packet.
type GMCPMessage struct {
	Package  string
	Raw      json.RawMessage
	Value    any
	OldValue any
}

// GMCPHandler implements telnet.OptionHandler for GMCP (option 201).
type GMCPHandler struct {
	mu            sync.RWMutex
	clientName    string
	clientVersion string
	packages      []string
	values        map[string]any
	items         map[string][]map[string]any
	initialized   bool
	onMessage     func(GMCPMessage)
	onItems       func(location string, items []map[string]any)
}

// NewGMCPHandler creates a generic GMCP handler.
func NewGMCPHandler(clientName, clientVersion string, packages []string, onMessage func(GMCPMessage), onItems func(location string, items []map[string]any)) *GMCPHandler {
	pkgs := DefaultGMCPPackages
	if len(packages) > 0 {
		pkgs = append([]string(nil), packages...)
	}
	if clientName == "" {
		clientName = "Abacura"
	}
	if clientVersion == "" {
		clientVersion = version.Version
	}
	return &GMCPHandler{
		clientName:    clientName,
		clientVersion: clientVersion,
		packages:      pkgs,
		values:        make(map[string]any),
		items:         make(map[string][]map[string]any),
		onMessage:     onMessage,
		onItems:       onItems,
	}
}

func (g *GMCPHandler) Code() byte { return telnet.OptGMCP }

// Reset clears cached GMCP packages and items when a session disconnects.
func (g *GMCPHandler) Reset() {
	g.mu.Lock()
	g.values = make(map[string]any)
	g.items = make(map[string][]map[string]any)
	g.initialized = false
	g.mu.Unlock()
}

func (g *GMCPHandler) OnWill(write func([]byte) error) {
	g.Reset()
	_ = write([]byte{telnet.IAC, telnet.DO, telnet.OptGMCP})
	_ = g.Send(write, "Core.Hello", map[string]string{
		"client":  g.clientName,
		"version": g.clientVersion,
	})
	g.mu.Lock()
	pkgs := append([]string(nil), g.packages...)
	g.initialized = true
	g.mu.Unlock()
	_ = g.Send(write, "Core.Supports.Set", pkgs)
}

func (g *GMCPHandler) OnWont(func([]byte) error) {}
func (g *GMCPHandler) OnDo(func([]byte) error)   {}
func (g *GMCPHandler) OnDont(func([]byte) error) {}

// Send encodes and writes a GMCP subnegotiation packet with proper IAC doubling.
func (g *GMCPHandler) Send(write func([]byte) error, pkg string, payload any) error {
	var body bytes.Buffer
	body.WriteString(pkg)
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("gmcp marshal %s: %w", pkg, err)
		}
		body.WriteByte(' ')
		body.Write(encoded)
	}

	raw := body.Bytes()
	out := make([]byte, 0, len(raw)+8)
	out = append(out, telnet.IAC, telnet.SB, telnet.OptGMCP)
	for _, b := range raw {
		out = append(out, b)
		if b == telnet.IAC {
			out = append(out, telnet.IAC)
		}
	}
	out = append(out, telnet.IAC, telnet.SE)
	return write(out)
}

// OnSubneg parses a single GMCP packet of the form "<Package> [<json>]".
func (g *GMCPHandler) OnSubneg(payload []byte, _ func([]byte) error) {
	raw := bytes.TrimSpace(payload)
	if len(raw) == 0 {
		return
	}

	pkgBytes, jsonBytes, _ := bytes.Cut(raw, []byte{' '})
	pkg := strings.TrimSpace(string(pkgBytes))
	if pkg == "" {
		return
	}

	jsonBytes = bytes.TrimSpace(jsonBytes)
	var decoded any
	var rawCopy json.RawMessage
	if len(jsonBytes) > 0 {
		rawCopy = append(json.RawMessage(nil), jsonBytes...)
		if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
			// Do not drop the session on a malformed GMCP packet.
			return
		}
	}

	g.mu.Lock()
	oldVal := g.values[pkg]
	g.values[pkg] = decoded
	var mergedLoc string
	var mergedItems []map[string]any
	if pkg == "Char.Items.List" || pkg == "Char.Items.Add" || pkg == "Char.Items.Remove" || pkg == "Char.Items.Update" {
		if loc, ok := g.applyItemDeltaLocked(pkg, decoded); ok {
			mergedLoc = loc
			mergedItems = cloneItemSlice(g.items[loc])
		}
	}
	g.mu.Unlock()

	if g.onMessage != nil {
		g.onMessage(GMCPMessage{
			Package:  pkg,
			Raw:      rawCopy,
			Value:    decoded,
			OldValue: oldVal,
		})
	}
	if mergedLoc != "" && g.onItems != nil {
		g.onItems(mergedLoc, mergedItems)
	}
}

// Snapshot returns a shallow copy of all current GMCP package values.
func (g *GMCPHandler) Snapshot() map[string]any {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make(map[string]any, len(g.values))
	for k, v := range g.values {
		out[k] = v
	}
	return out
}

// Value returns the latest decoded value for a GMCP package.
func (g *GMCPHandler) Value(pkg string) (any, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	v, ok := g.values[pkg]
	return v, ok
}

// Items returns the merged item list for a location (e.g., "inv", "worn", "room").
func (g *GMCPHandler) Items(location string) []map[string]any {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return cloneItemSlice(g.items[location])
}

func itemIdentity(item map[string]any) (string, any, bool) {
	if v, ok := item["id"]; ok {
		return "id", v, true
	}
	if v, ok := item["slot"]; ok {
		return "slot", v, true
	}
	return "", nil, false
}

func (g *GMCPHandler) applyItemDeltaLocked(pkg string, val any) (string, bool) {
	m, ok := val.(map[string]any)
	if !ok {
		return "", false
	}
	loc, _ := m["location"].(string)

	if pkg == "Char.Items.List" {
		rawItems, _ := m["items"].([]any)
		list := make([]map[string]any, 0, len(rawItems))
		for _, ri := range rawItems {
			if im, ok := ri.(map[string]any); ok {
				list = append(list, im)
			}
		}
		g.items[loc] = list
		return loc, true
	}

	item, ok := m["item"].(map[string]any)
	if !ok {
		return "", false
	}
	list := g.items[loc]
	idKey, idVal, hasID := itemIdentity(item)
	idx := -1
	if hasID {
		for i, existing := range list {
			ek, ev, ok := itemIdentity(existing)
			if ok && ek == idKey && fmt.Sprint(ev) == fmt.Sprint(idVal) {
				idx = i
				break
			}
		}
	}

	switch pkg {
	case "Char.Items.Remove":
		if idx >= 0 {
			list = append(list[:idx], list[idx+1:]...)
		} else {
			// Fallback: remove first exact JSON match.
			want, _ := json.Marshal(item)
			for i, existing := range list {
				got, _ := json.Marshal(existing)
				if bytes.Equal(want, got) {
					list = append(list[:i], list[i+1:]...)
					break
				}
			}
		}
	default: // Add or Update
		if idx >= 0 {
			list[idx] = item
		} else {
			list = append(list, item)
		}
	}

	g.items[loc] = list
	return loc, true
}

func cloneItemSlice(in []map[string]any) []map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make([]map[string]any, len(in))
	copy(out, in)
	return out
}
