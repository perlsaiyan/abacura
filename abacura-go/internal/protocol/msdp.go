package protocol

import (
	"bytes"
	"sync"

	"github.com/perlsaiyan/abacura/abacura-go/internal/telnet"
)

// MSDP wire protocol delimiters.
const (
	MSDPVar        byte = 1
	MSDPVal        byte = 2
	MSDPTableOpen  byte = 3
	MSDPTableClose byte = 4
	MSDPArrayOpen  byte = 5
	MSDPArrayClose byte = 6
)

// MSDPMessage represents one decoded MSDP variable update.
type MSDPMessage struct {
	Variable string
	Value    any // string, map[string]any, or []any
	OldValue any
}

// MSDPHandler implements generic recursive MSDP (option 69) parsing with zero MUD-specific logic.
type MSDPHandler struct {
	mu          sync.RWMutex
	values      map[string]any
	initialized bool
	autoReport  bool
	onMessage   func(MSDPMessage)
}

// NewMSDPHandler creates a generic MSDP handler. If autoReport is true, it requests
// REPORTABLE_VARIABLES on WILL and subscribes to all reported variables automatically.
func NewMSDPHandler(autoReport bool, onMessage func(MSDPMessage)) *MSDPHandler {
	return &MSDPHandler{
		values:     make(map[string]any),
		autoReport: autoReport,
		onMessage:  onMessage,
	}
}

func (m *MSDPHandler) Code() byte { return telnet.OptMSDP }

func (m *MSDPHandler) OnWill(write func([]byte) error) {
	// Reset stale pre-disconnect state & subscription flag so reconnects always
	// re-subscribe to REPORTABLE_VARIABLES and never carry stale QUEUE/vitals values.
	m.Reset()
	_ = write([]byte{telnet.IAC, telnet.DO, telnet.OptMSDP})
	if m.autoReport {
		_ = m.SendCommand(write, "LIST", "REPORTABLE_VARIABLES")
	}
}

// Reset clears cached MSDP variables and marks auto-reporting uninitialized so a
// subsequent reconnect re-subscribes cleanly without leaking stale values (e.g. QUEUE).
func (m *MSDPHandler) Reset() {
	m.mu.Lock()
	m.values = make(map[string]any)
	m.initialized = false
	m.mu.Unlock()
}

// SetLocal overwrites a cached MSDP variable locally (e.g. zeroing QUEUE on Menu/Dead).
func (m *MSDPHandler) SetLocal(key string, val any) {
	m.mu.Lock()
	m.values[key] = val
	m.mu.Unlock()
}

func (m *MSDPHandler) OnWont(func([]byte) error) {}
func (m *MSDPHandler) OnDo(func([]byte) error)   {}
func (m *MSDPHandler) OnDont(func([]byte) error) {}

// SendCommand sends an MSDP subnegotiation command with one or more VAL arguments.
func (m *MSDPHandler) SendCommand(write func([]byte) error, variable string, vals ...string) error {
	var buf bytes.Buffer
	buf.Write([]byte{telnet.IAC, telnet.SB, telnet.OptMSDP, MSDPVar})
	buf.WriteString(variable)
	for _, v := range vals {
		buf.WriteByte(MSDPVal)
		buf.WriteString(v)
	}
	buf.Write([]byte{telnet.IAC, telnet.SE})
	return write(buf.Bytes())
}

// OnSubneg parses one or more MSDP VAR/VAL pairs recursively (handling nested tables & arrays).
func (m *MSDPHandler) OnSubneg(payload []byte, write func([]byte) error) {
	pairs := ParseMSDP(payload)
	for _, pair := range pairs {
		m.mu.Lock()
		oldVal := m.values[pair.Key]
		m.values[pair.Key] = pair.Val
		shouldReport := false
		var reportVars []string
		if m.autoReport && !m.initialized && pair.Key == "REPORTABLE_VARIABLES" {
			if arr, ok := pair.Val.([]any); ok {
				for _, elem := range arr {
					if s, ok := elem.(string); ok && s != "" {
						reportVars = append(reportVars, s)
					}
				}
				if len(reportVars) > 0 {
					m.initialized = true
					shouldReport = true
				}
			}
		}
		m.mu.Unlock()

		if shouldReport && write != nil {
			_ = m.SendCommand(write, "REPORT", reportVars...)
		}

		if m.onMessage != nil {
			m.onMessage(MSDPMessage{
				Variable: pair.Key,
				Value:    pair.Val,
				OldValue: oldVal,
			})
		}
	}
}

// Snapshot returns a copy of current MSDP variable values.
func (m *MSDPHandler) Snapshot() map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]any, len(m.values))
	for k, v := range m.values {
		out[k] = v
	}
	return out
}

// Value returns the latest value for a specific MSDP variable.
func (m *MSDPHandler) Value(name string) (any, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.values[name]
	return v, ok
}

// MSDPPair is an ordered key/value pair parsed from an MSDP payload.
type MSDPPair struct {
	Key string
	Val any
}

// ParseMSDP parses an MSDP payload into ordered VAR/VAL pairs, recursively decoding
// MSDP tables (map[string]any) and arrays ([]any), and stripping ANSI codes from strings.
func ParseMSDP(data []byte) []MSDPPair {
	p := &msdpParser{data: data}
	var out []MSDPPair
	for p.pos < len(p.data) {
		if p.data[p.pos] != MSDPVar {
			p.pos++
			continue
		}
		p.pos++ // skip MSDPVar
		key := p.readString()
		var val any = ""
		if p.pos < len(p.data) && p.data[p.pos] == MSDPVal {
			p.pos++ // skip MSDPVal
			val = p.readValue()
		}
		if key != "" {
			out = append(out, MSDPPair{Key: key, Val: val})
		}
	}
	return out
}

type msdpParser struct {
	data []byte
	pos  int
}

func (p *msdpParser) readString() string {
	start := p.pos
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == MSDPVar || b == MSDPVal || b == MSDPTableOpen || b == MSDPTableClose || b == MSDPArrayOpen || b == MSDPArrayClose {
			break
		}
		p.pos++
	}
	return telnet.StripANSI(string(p.data[start:p.pos]))
}

func (p *msdpParser) readValue() any {
	if p.pos >= len(p.data) {
		return ""
	}
	switch p.data[p.pos] {
	case MSDPTableOpen:
		return p.readTable()
	case MSDPArrayOpen:
		return p.readArray()
	default:
		return p.readString()
	}
}

func (p *msdpParser) readTable() map[string]any {
	p.pos++ // skip MSDPTableOpen
	tbl := make(map[string]any)
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == MSDPTableClose {
			p.pos++
			break
		}
		if b == MSDPVar {
			p.pos++
			key := p.readString()
			var val any = ""
			if p.pos < len(p.data) && p.data[p.pos] == MSDPVal {
				p.pos++
				val = p.readValue()
			}
			if key != "" {
				tbl[key] = val
			}
		} else {
			p.pos++
		}
	}
	return tbl
}

func (p *msdpParser) readArray() []any {
	p.pos++ // skip MSDPArrayOpen
	var arr []any
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == MSDPArrayClose {
			p.pos++
			break
		}
		if b == MSDPVal {
			p.pos++
			arr = append(arr, p.readValue())
		} else {
			p.pos++
		}
	}
	return arr
}
