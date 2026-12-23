package telnet

import (
	"bytes"
	"compress/zlib"
	"net"
	"testing"
	"time"
)

func TestParserChunkedAndBareSE(t *testing.T) {
	var lines []string
	var prompts []string
	var subnegOpt byte
	var subnegPayload []byte

	p := NewParser(
		func(raw, stripped string) { lines = append(lines, stripped) },
		func(raw, stripped string) { prompts = append(prompts, stripped) },
		nil,
		func(opt byte, payload []byte) {
			subnegOpt = opt
			subnegPayload = append([]byte(nil), payload...)
		},
		nil,
	)

	// Build stream with ANSI line, GMCP subneg containing a bare SE (0xF0) and escaped IAC (0xFF 0xFF),
	// and a GA-terminated prompt.
	var stream bytes.Buffer
	stream.WriteString("\x1b[1;32mWelcome to Abacura!\x1b[0m\r\n")
	stream.Write([]byte{IAC, SB, OptGMCP})
	stream.WriteString("Test.Pkg ")
	stream.Write([]byte{SE, IAC, IAC, 'x'}) // bare SE + escaped IAC inside payload
	stream.Write([]byte{IAC, SE})
	stream.WriteString("<100hp 50mp> ")
	stream.Write([]byte{IAC, GA})

	// Feed in awkward 3-byte chunks to test cross-boundary state transitions.
	raw := stream.Bytes()
	for i := 0; i < len(raw); i += 3 {
		end := min(i+3, len(raw))
		if err := p.Feed(raw[i:end]); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
	}

	if len(lines) != 1 || lines[0] != "Welcome to Abacura!" {
		t.Fatalf("unexpected lines: %#v", lines)
	}
	if subnegOpt != OptGMCP {
		t.Fatalf("expected GMCP option %d, got %d", OptGMCP, subnegOpt)
	}
	wantPayload := append([]byte("Test.Pkg "), SE, IAC, 'x')
	if !bytes.Equal(subnegPayload, wantPayload) {
		t.Fatalf("subneg payload mismatch:\ngot:  %v\nwant: %v", subnegPayload, wantPayload)
	}
	if len(prompts) != 1 || prompts[0] != "<100hp 50mp> " {
		t.Fatalf("unexpected prompts: %#v", prompts)
	}
}

func TestParserMCCP2Transition(t *testing.T) {
	var lines []string
	var mccpTriggered bool

	var p *Parser
	p = NewParser(
		func(raw, stripped string) { lines = append(lines, stripped) },
		nil, nil, nil,
		func(remainder []byte) error {
			mccpTriggered = true
			zr, err := zlib.NewReader(bytes.NewReader(remainder))
			if err != nil {
				return err
			}
			defer zr.Close()
			var decomp bytes.Buffer
			if _, err := decomp.ReadFrom(zr); err != nil {
				return err
			}
			return p.Feed(decomp.Bytes())
		},
	)

	// Compress payload that follows IAC SB MCCP2 IAC SE.
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte("Compressed line 1\r\nCompressed line 2\r\n"))
	_ = zw.Close()

	var packet bytes.Buffer
	packet.WriteString("Plain line before MCCP2\r\n")
	packet.Write([]byte{IAC, SB, OptMCCP2, IAC, SE})
	packet.Write(zbuf.Bytes())

	if err := p.Feed(packet.Bytes()); err != nil {
		t.Fatalf("Feed with MCCP2 failed: %v", err)
	}
	if !mccpTriggered {
		t.Fatalf("expected MCCP2 callback to trigger")
	}
	want := []string{"Plain line before MCCP2", "Compressed line 1", "Compressed line 2"}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines (%v), want %d", len(lines), lines, len(want))
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line[%d] = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestEchoOptionNoOscillationLoop(t *testing.T) {
	evCh := make(chan Event, 16)
	c := NewClient(DialConfig{Host: "127.0.0.1", Port: 4000}, evCh)

	// Repeated WILL ECHO should only emit one PasswordOn=true transition.
	c.handleOption(WILL, OptEcho)
	c.handleOption(WILL, OptEcho)
	c.handleOption(WONT, OptEcho)
	c.handleOption(WONT, OptEcho)

	var pwEvents []bool
	for len(evCh) > 0 {
		ev := <-evCh
		if ev.Kind == EventPasswordMode {
			pwEvents = append(pwEvents, ev.PasswordOn)
		}
	}
	if len(pwEvents) != 2 || !pwEvents[0] || pwEvents[1] {
		t.Fatalf("expected exactly [true, false] password mode transitions, got %v", pwEvents)
	}
}

func TestMSPOptionNegotiation(t *testing.T) {
	srvConn, cliConn := net.Pipe()
	defer srvConn.Close()
	defer cliConn.Close()

	evCh := make(chan Event, 8)
	c := NewClient(DialConfig{Host: "127.0.0.1", Port: 4000}, evCh)
	c.conn = cliConn

	done := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 16)
		_ = srvConn.SetReadDeadline(time.Now().Add(time.Second))
		n, _ := srvConn.Read(buf)
		done <- buf[:n]
	}()

	c.handleOption(WILL, OptMSP)
	got := <-done
	want := []byte{IAC, DO, OptMSP}
	if !bytes.Equal(got, want) {
		t.Fatalf("MSP reply = %v, want %v (IAC DO MSP=90)", got, want)
	}
}
