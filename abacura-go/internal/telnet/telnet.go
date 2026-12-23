package telnet

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Standard telnet command bytes.
const (
	SE   byte = 240
	NOP  byte = 241
	DM   byte = 242
	BRK  byte = 243
	IP   byte = 244
	AO   byte = 245
	AYT  byte = 246
	EC   byte = 247
	EL   byte = 248
	GA   byte = 249
	SB   byte = 250
	WILL byte = 251
	WONT byte = 252
	DO   byte = 253
	DONT byte = 254
	IAC  byte = 255
	EOR  byte = 239
)

// Common MUD telnet option codes.
const (
	OptEcho     byte = 1
	OptSGA      byte = 3
	OptTTYPE    byte = 24
	OptEOR      byte = 25
	OptNAWS     byte = 31
	OptMSDP     byte = 69
	OptMCCP2    byte = 86
	OptMSP      byte = 90
	OptGMCP     byte = 201
)

// TTYPE subnegotiation constants.
const (
	TTYPEIs   byte = 0
	TTYPESend byte = 1
)

var ansiRegexp = regexp.MustCompile(`\x1b(?:[@-Z\\-_]|\[[0-?]*[ -/]*[@-~])`)

// StripANSI removes ANSI escape sequences from s.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	return ansiRegexp.ReplaceAllString(s, "")
}

// EventKind categorizes parsed telnet events emitted by the state machine.
type EventKind int

const (
	EventLine EventKind = iota
	EventPrompt
	EventSubneg
	EventOption
	EventPasswordMode
	EventConnected
	EventDisconnected
	EventError
)

// Event is emitted from the telnet reader goroutine.
type Event struct {
	Kind       EventKind
	Text       string // raw ANSI text for EventLine / EventPrompt
	Stripped   string // ANSI-stripped text
	Command    byte   // WILL/WONT/DO/DONT for EventOption
	Option     byte   // telnet option code
	Payload    []byte // subnegotiation payload (excluding option byte)
	PasswordOn bool   // for EventPasswordMode
	Err        error  // for EventDisconnected / EventError
}

// OptionHandler handles option negotiation and subnegotiation for a telnet option code.
type OptionHandler interface {
	Code() byte
	OnWill(write func([]byte) error)
	OnWont(write func([]byte) error)
	OnDo(write func([]byte) error)
	OnDont(write func([]byte) error)
	OnSubneg(payload []byte, write func([]byte) error)
}

// DialConfig controls TCP/TLS dialing and prompt flush behavior.
type DialConfig struct {
	Host          string
	Port          int
	TLS           bool
	TLSInsecure   bool
	UseGA         bool
	PromptFlush   time.Duration // fallback flush for non-GA prompts (default 25ms)
	ReadBufSize   int           // chunk read size (default 4096)
	TermWidth     uint16
	TermHeight    uint16
	ClientName    string
	ClientVersion string
}

// Client manages a single chunk-buffered telnet/TLS connection with MCCP2 support.
type Client struct {
	cfg      DialConfig
	handlers map[byte]OptionHandler
	events   chan<- Event

	mu         sync.Mutex
	conn       net.Conn
	closed     bool
	nawsSent   bool
	echoHidden bool
	remoteOpts map[byte]bool
	localOpts  map[byte]bool
	ttypeIdx   int
	ttypes     []string
	lastSend   time.Time
}

// NewClient constructs a new telnet client emitting parsed events onto events.
func NewClient(cfg DialConfig, events chan<- Event) *Client {
	if cfg.PromptFlush <= 0 {
		cfg.PromptFlush = 25 * time.Millisecond
	}
	if cfg.ReadBufSize <= 0 {
		cfg.ReadBufSize = 4096
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "ABACURA"
	}
	if cfg.TermWidth == 0 {
		cfg.TermWidth = 120
	}
	if cfg.TermHeight == 0 {
		cfg.TermHeight = 40
	}
	return &Client{
		cfg:        cfg,
		handlers:   make(map[byte]OptionHandler),
		events:     events,
		remoteOpts: make(map[byte]bool),
		localOpts:  make(map[byte]bool),
		ttypes: []string{
			cfg.ClientName,
			"XTERM-256COLOR",
			"MTTS 269", // ANSI + VT100 + UTF-8 + 256 colors + TrueColor
		},
	}
}

// RegisterHandler registers an OptionHandler (e.g., GMCP, MSDP).
func (c *Client) RegisterHandler(h OptionHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers[h.Code()] = h
}

// Connect dials the server and runs the read loop until ctx is cancelled or the connection closes.
func (c *Client) Connect(ctx context.Context) error {
	addr := net.JoinHostPort(c.cfg.Host, fmt.Sprintf("%d", c.cfg.Port))
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}

	var conn net.Conn
	var err error
	if c.cfg.TLS {
		tlsCfg := &tls.Config{
			ServerName:         c.cfg.Host,
			InsecureSkipVerify: c.cfg.TLSInsecure, //nolint:gosec // user-configurable for self-signed MUD certs
			MinVersion:         tls.VersionTLS12,
		}
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.conn = conn
	c.closed = false
	c.nawsSent = false
	c.echoHidden = false
	clear(c.remoteOpts)
	clear(c.localOpts)
	c.ttypeIdx = 0
	c.lastSend = time.Now()
	c.mu.Unlock()

	c.emit(Event{Kind: EventConnected})

	// Close connection when context cancels so blocked reads wake immediately.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-done:
		}
	}()
	defer close(done)

	err = c.readLoop(ctx, conn)
	_ = c.Close()
	c.emit(Event{Kind: EventDisconnected, Err: err})
	return err
}

// WriteRaw writes raw bytes to the active connection.
func (c *Client) WriteRaw(p []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil || c.closed {
		return errors.New("not connected")
	}
	_, err := c.conn.Write(p)
	if err == nil {
		c.lastSend = time.Now()
	}
	return err
}

// SendLine writes a line terminated with CRLF to the MUD.
func (c *Client) SendLine(line string) error {
	line = strings.TrimRight(line, "\r\n")
	return c.WriteRaw([]byte(line + "\r\n"))
}

// SendNAWS sends a NAWS (window size) subnegotiation if connected.
func (c *Client) SendNAWS(width, height uint16) error {
	c.mu.Lock()
	c.cfg.TermWidth = width
	c.cfg.TermHeight = height
	nawsEnabled := c.nawsSent
	c.mu.Unlock()

	if !nawsEnabled {
		return nil
	}
	return c.writeNAWS(width, height)
}

func (c *Client) writeNAWS(width, height uint16) error {
	var raw [4]byte
	binary.BigEndian.PutUint16(raw[0:2], width)
	binary.BigEndian.PutUint16(raw[2:4], height)

	buf := make([]byte, 0, 12)
	buf = append(buf, IAC, SB, OptNAWS)
	for _, b := range raw {
		buf = append(buf, b)
		if b == IAC {
			buf = append(buf, IAC)
		}
	}
	buf = append(buf, IAC, SE)
	return c.WriteRaw(buf)
}

// LastSend returns the timestamp of the last write to the socket.
func (c *Client) LastSend() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSend
}

// ResetEchoHidden clears the cached remote ECHO hidden state so future password prompts mask properly.
func (c *Client) ResetEchoHidden() {
	c.mu.Lock()
	c.echoHidden = false
	c.mu.Unlock()
}

// Close closes the underlying connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *Client) emit(ev Event) {
	if c.events != nil {
		c.events <- ev
	}
}

// Parser implements a chunk-driven telnet state machine (also usable directly in unit tests).
type Parser struct {
	state      parseState
	cmdByte    byte
	sbOption   byte
	sbBuf      bytes.Buffer
	lineBuf    bytes.Buffer
	onLine     func(raw, stripped string)
	onPrompt   func(raw, stripped string)
	onCommand  func(cmd, opt byte)
	onSubneg   func(opt byte, payload []byte)
	onMCCP2    func(remainder []byte) error
}

type parseState int

const (
	stateData parseState = iota
	stateIAC
	stateCmd
	stateSBOption
	stateSBData
	stateSBIAC
)

// NewParser creates a standalone telnet byte-stream parser.
func NewParser(
	onLine func(raw, stripped string),
	onPrompt func(raw, stripped string),
	onCommand func(cmd, opt byte),
	onSubneg func(opt byte, payload []byte),
	onMCCP2 func(remainder []byte) error,
) *Parser {
	return &Parser{
		onLine:    onLine,
		onPrompt:  onPrompt,
		onCommand: onCommand,
		onSubneg:  onSubneg,
		onMCCP2:   onMCCP2,
	}
}

// Feed processes an arbitrary chunk of bytes in O(len(chunk)) time with zero per-byte syscalls.
func (p *Parser) Feed(chunk []byte) error {
	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		switch p.state {
		case stateData:
			switch b {
			case IAC:
				p.state = stateIAC
			case '\r':
				// Ignore CR; LF terminates lines.
			case '\n':
				p.flushLine()
			case '\t':
				p.lineBuf.WriteString("        ")
			case 0x00:
				// Ignore NUL bytes.
			default:
				p.lineBuf.WriteByte(b)
			}

		case stateIAC:
			switch b {
			case IAC:
				p.lineBuf.WriteByte(IAC)
				p.state = stateData
			case WILL, WONT, DO, DONT:
				p.cmdByte = b
				p.state = stateCmd
			case SB:
				p.sbBuf.Reset()
				p.state = stateSBOption
			case GA, EOR:
				p.flushPrompt()
				p.state = stateData
			case NOP, DM, BRK, IP, AO, AYT, EC, EL, SE:
				p.state = stateData
			default:
				p.state = stateData
			}

		case stateCmd:
			if p.onCommand != nil {
				p.onCommand(p.cmdByte, b)
			}
			p.state = stateData

		case stateSBOption:
			p.sbOption = b
			p.state = stateSBData

		case stateSBData:
			if b == IAC {
				p.state = stateSBIAC
			} else {
				p.sbBuf.WriteByte(b)
			}

		case stateSBIAC:
			switch b {
			case SE:
				opt := p.sbOption
				payload := append([]byte(nil), p.sbBuf.Bytes()...)
				p.sbBuf.Reset()
				p.state = stateData

				if opt == OptMCCP2 {
					// Immediately after IAC SB MCCP2 IAC SE, the rest of the stream is zlib-compressed!
					if p.onMCCP2 != nil {
						return p.onMCCP2(chunk[i+1:])
					}
					return nil
				}
				if p.onSubneg != nil {
					p.onSubneg(opt, payload)
				}
			case IAC:
				// Escaped 0xFF inside subnegotiation payload.
				p.sbBuf.WriteByte(IAC)
				p.state = stateSBData
			default:
				// Unexpected byte after IAC in SB; keep both and continue.
				p.sbBuf.WriteByte(IAC)
				p.sbBuf.WriteByte(b)
				p.state = stateSBData
			}
		}
	}
	return nil
}

// HasPendingLine reports whether buffered characters exist without a trailing newline/GA.
func (p *Parser) HasPendingLine() bool {
	return p.lineBuf.Len() > 0 && p.state == stateData
}

// FlushPrompt flushes any pending partial line as a prompt (used by non-GA idle flush).
func (p *Parser) FlushPrompt() {
	if p.lineBuf.Len() > 0 {
		p.flushPrompt()
	}
}

func (p *Parser) flushLine() {
	raw := p.lineBuf.String()
	p.lineBuf.Reset()
	if p.onLine != nil {
		p.onLine(raw, StripANSI(raw))
	}
}

func (p *Parser) flushPrompt() {
	raw := p.lineBuf.String()
	p.lineBuf.Reset()
	if p.onPrompt != nil {
		p.onPrompt(raw, StripANSI(raw))
	}
}

// readLoop reads chunked data from conn, supporting mid-stream MCCP2 zlib transition
// and low-latency non-GA prompt flushing via read deadlines.
func (c *Client) readLoop(ctx context.Context, conn net.Conn) error {
	var (
		rawReader = bufio.NewReaderSize(conn, c.cfg.ReadBufSize)
		src       io.Reader = rawReader
		zReader   io.ReadCloser
		chunk     = make([]byte, c.cfg.ReadBufSize)
	)
	defer func() {
		if zReader != nil {
			_ = zReader.Close()
		}
	}()

	var parser *Parser
	parser = NewParser(
		func(raw, stripped string) {
			c.emit(Event{Kind: EventLine, Text: raw, Stripped: stripped})
		},
		func(raw, stripped string) {
			c.emit(Event{Kind: EventPrompt, Text: raw, Stripped: stripped})
		},
		func(cmd, opt byte) {
			c.handleOption(cmd, opt)
		},
		func(opt byte, payload []byte) {
			c.handleSubneg(opt, payload)
		},
		func(remainder []byte) error {
			// Switch stream to zlib decompression starting immediately at remainder + rawReader.
			combined := io.MultiReader(bytes.NewReader(remainder), rawReader)
			zr, err := zlib.NewReader(combined)
			if err != nil {
				return fmt.Errorf("mccp2 zlib init: %w", err)
			}
			if zReader != nil {
				_ = zReader.Close()
			}
			zReader = zr
			src = zr
			return nil
		},
	)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// If the MUD doesn't send GA/EOR and we have partial text buffered,
		// set a short read deadline so prompts flush promptly without polling when idle!
		if !c.cfg.UseGA && parser.HasPendingLine() {
			_ = conn.SetReadDeadline(time.Now().Add(c.cfg.PromptFlush))
		} else {
			_ = conn.SetReadDeadline(time.Time{})
		}

		n, err := src.Read(chunk)
		if n > 0 {
			if feedErr := parser.Feed(chunk[:n]); feedErr != nil {
				return feedErr
			}
		}
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				parser.FlushPrompt()
				continue
			}
			if errors.Is(err, io.EOF) {
				parser.FlushPrompt()
				return nil
			}
			return err
		}
	}
}

func (c *Client) handleOption(cmd, opt byte) {
	c.mu.Lock()
	h := c.handlers[opt]
	c.mu.Unlock()

	if h != nil {
		switch cmd {
		case WILL:
			h.OnWill(c.WriteRaw)
		case WONT:
			h.OnWont(c.WriteRaw)
		case DO:
			h.OnDo(c.WriteRaw)
		case DONT:
			h.OnDont(c.WriteRaw)
		}
		c.emit(Event{Kind: EventOption, Command: cmd, Option: opt})
		return
	}

	switch opt {
	case OptEcho:
		// MUD servers (especially CircleMUD/Kallisti) toggle WILL/WONT ECHO for passwords
		// without RFC 1143 Q-state tracking; replying DO/DONT causes an infinite flicker loop.
		// Track state cleanly and emit only on transitions.
		c.mu.Lock()
		changed := false
		if cmd == WILL && !c.echoHidden {
			c.echoHidden = true
			changed = true
		} else if cmd == WONT && c.echoHidden {
			c.echoHidden = false
			changed = true
		}
		hidden := c.echoHidden
		c.mu.Unlock()
		if changed {
			c.emit(Event{Kind: EventPasswordMode, PasswordOn: hidden})
		}

	case OptSGA:
		c.mu.Lock()
		if cmd == WILL && !c.remoteOpts[OptSGA] {
			c.remoteOpts[OptSGA] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, DO, OptSGA})
		} else if cmd == DO && !c.localOpts[OptSGA] {
			c.localOpts[OptSGA] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, WILL, OptSGA})
		} else {
			c.mu.Unlock()
		}

	case OptEOR:
		c.mu.Lock()
		if cmd == WILL && !c.remoteOpts[OptEOR] {
			c.remoteOpts[OptEOR] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, DO, OptEOR})
		} else {
			c.mu.Unlock()
		}

	case OptMCCP2:
		c.mu.Lock()
		if cmd == WILL && !c.remoteOpts[OptMCCP2] {
			c.remoteOpts[OptMCCP2] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, DO, OptMCCP2})
		} else {
			c.mu.Unlock()
		}

	case OptMSP:
		// MUD Sound Protocol (option 90): accept server WILL MSP so !!SOUND(...) cues flow cleanly.
		c.mu.Lock()
		if cmd == WILL && !c.remoteOpts[OptMSP] {
			c.remoteOpts[OptMSP] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, DO, OptMSP})
		} else {
			c.mu.Unlock()
		}

	case OptTTYPE:
		c.mu.Lock()
		if cmd == DO && !c.localOpts[OptTTYPE] {
			c.localOpts[OptTTYPE] = true
			c.mu.Unlock()
			_ = c.WriteRaw([]byte{IAC, WILL, OptTTYPE})
		} else {
			c.mu.Unlock()
		}

	case OptNAWS:
		if cmd == DO {
			c.mu.Lock()
			first := !c.nawsSent
			c.nawsSent = true
			w, ht := c.cfg.TermWidth, c.cfg.TermHeight
			c.mu.Unlock()
			if first {
				_ = c.WriteRaw([]byte{IAC, WILL, OptNAWS})
			}
			_ = c.writeNAWS(w, ht)
		}

	default:
		// Refuse unknown options once per connection per RFC 1143.
		c.mu.Lock()
		switch cmd {
		case WILL:
			if !c.remoteOpts[opt] {
				c.remoteOpts[opt] = true
				c.mu.Unlock()
				_ = c.WriteRaw([]byte{IAC, DONT, opt})
			} else {
				c.mu.Unlock()
			}
		case DO:
			if !c.localOpts[opt] {
				c.localOpts[opt] = true
				c.mu.Unlock()
				_ = c.WriteRaw([]byte{IAC, WONT, opt})
			} else {
				c.mu.Unlock()
			}
		default:
			c.mu.Unlock()
		}
	}

	c.emit(Event{Kind: EventOption, Command: cmd, Option: opt})
}

func (c *Client) handleSubneg(opt byte, payload []byte) {
	if opt == OptTTYPE && len(payload) > 0 && payload[0] == TTYPESend {
		c.mu.Lock()
		idx := c.ttypeIdx
		if idx >= len(c.ttypes) {
			idx = len(c.ttypes) - 1
		} else {
			c.ttypeIdx++
		}
		term := c.ttypes[idx]
		c.mu.Unlock()

		resp := make([]byte, 0, len(term)+6)
		resp = append(resp, IAC, SB, OptTTYPE, TTYPEIs)
		resp = append(resp, []byte(term)...)
		resp = append(resp, IAC, SE)
		_ = c.WriteRaw(resp)
		return
	}

	c.mu.Lock()
	h := c.handlers[opt]
	c.mu.Unlock()

	if h != nil {
		h.OnSubneg(payload, c.WriteRaw)
	}
	c.emit(Event{Kind: EventSubneg, Option: opt, Payload: payload})
}
