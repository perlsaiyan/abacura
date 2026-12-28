package protocol

import (
	"bytes"
	"testing"
)

func TestGMCPItemDeltaMerge(t *testing.T) {
	var lastLoc string
	var lastItems []map[string]any

	g := NewGMCPHandler("Abacura", "2.0", nil, nil, func(loc string, items []map[string]any) {
		lastLoc = loc
		lastItems = items
	})

	g.OnSubneg([]byte(`Char.Items.List {"location":"worn","items":[{"slot":"wield","name":"iron sword"},{"slot":"head","name":"cap"}]}`), nil)
	if lastLoc != "worn" || len(lastItems) != 2 {
		t.Fatalf("expected 2 worn items, got loc=%q len=%d", lastLoc, len(lastItems))
	}

	g.OnSubneg([]byte(`Char.Items.Update {"location":"worn","item":{"slot":"wield","name":"flaming sword"}}`), nil)
	items := g.Items("worn")
	if len(items) != 2 || items[0]["name"] != "flaming sword" {
		t.Fatalf("expected updated wield item, got %#v", items)
	}

	g.OnSubneg([]byte(`Char.Items.Remove {"location":"worn","item":{"slot":"head","name":"cap"}}`), nil)
	items = g.Items("worn")
	if len(items) != 1 || items[0]["slot"] != "wield" {
		t.Fatalf("expected head removed, got %#v", items)
	}
}

func TestMSDPGenericRecursiveParser(t *testing.T) {
	// Build MSDP payload with nested array of tables (like GROUP) + plain table (like ROOM_EXITS).
	var buf bytes.Buffer
	// REPORTABLE_VARIABLES = [HEALTH, MANA]
	buf.WriteByte(MSDPVar)
	buf.WriteString("REPORTABLE_VARIABLES")
	buf.WriteByte(MSDPVal)
	buf.WriteByte(MSDPArrayOpen)
	buf.WriteByte(MSDPVal)
	buf.WriteString("HEALTH")
	buf.WriteByte(MSDPVal)
	buf.WriteString("MANA")
	buf.WriteByte(MSDPArrayClose)

	// ROOM_EXITS = {north: "1001", east: "1002"}
	buf.WriteByte(MSDPVar)
	buf.WriteString("ROOM_EXITS")
	buf.WriteByte(MSDPVal)
	buf.WriteByte(MSDPTableOpen)
	buf.WriteByte(MSDPVar)
	buf.WriteString("north")
	buf.WriteByte(MSDPVal)
	buf.WriteString("\x1b[32m1001\x1b[0m")
	buf.WriteByte(MSDPVar)
	buf.WriteString("east")
	buf.WriteByte(MSDPVal)
	buf.WriteString("1002")
	buf.WriteByte(MSDPTableClose)

	var sent [][]byte
	write := func(p []byte) error {
		sent = append(sent, append([]byte(nil), p...))
		return nil
	}

	h := NewMSDPHandler(true, nil)
	h.OnSubneg(buf.Bytes(), write)

	if len(sent) != 1 {
		t.Fatalf("expected auto REPORT command to be sent once, got %d writes", len(sent))
	}

	exitsVal, ok := h.Value("ROOM_EXITS")
	if !ok {
		t.Fatalf("ROOM_EXITS missing")
	}
	exits := exitsVal.(map[string]any)
	if exits["north"] != "1001" || exits["east"] != "1002" {
		t.Fatalf("unexpected exits map: %#v", exits)
	}
}

func TestMSDPResetAndReconnectResubscribes(t *testing.T) {
	var reportable bytes.Buffer
	reportable.WriteByte(MSDPVar)
	reportable.WriteString("REPORTABLE_VARIABLES")
	reportable.WriteByte(MSDPVal)
	reportable.WriteByte(MSDPArrayOpen)
	reportable.WriteByte(MSDPVal)
	reportable.WriteString("QUEUE")
	reportable.WriteByte(MSDPArrayClose)

	var queueFour bytes.Buffer
	queueFour.WriteByte(MSDPVar)
	queueFour.WriteString("QUEUE")
	queueFour.WriteByte(MSDPVal)
	queueFour.WriteString("4")

	var sent [][]byte
	write := func(p []byte) error {
		sent = append(sent, append([]byte(nil), p...))
		return nil
	}

	h := NewMSDPHandler(true, nil)
	h.OnSubneg(reportable.Bytes(), write)
	h.OnSubneg(queueFour.Bytes(), write)
	if v, ok := h.Value("QUEUE"); !ok || v != "4" {
		t.Fatalf("expected QUEUE=4 before disconnect, got %v (ok=%v)", v, ok)
	}

	// Simulate reconnect: OnWill must clear stale QUEUE and re-enable REPORT auto-subscription.
	sent = nil
	h.OnWill(write)
	if _, ok := h.Value("QUEUE"); ok {
		t.Fatalf("expected stale QUEUE cleared on reconnect OnWill")
	}
	h.OnSubneg(reportable.Bytes(), write)
	var sawReport bool
	for _, pkt := range sent {
		if bytes.Contains(pkt, []byte("REPORT")) && bytes.Contains(pkt, []byte("QUEUE")) {
			sawReport = true
		}
	}
	if !sawReport {
		t.Fatalf("expected REPORT QUEUE re-subscription after reconnect, got %d writes", len(sent))
	}
}

func TestGMCPDefaultSupportsCharMetaAndSend(t *testing.T) {
	var sent [][]byte
	write := func(p []byte) error {
		sent = append(sent, append([]byte(nil), p...))
		return nil
	}

	g := NewGMCPHandler("Abacura", "2.0.0", nil, nil, nil)
	g.OnWill(write)

	var sawMetaSupport bool
	for _, pkt := range sent {
		if bytes.Contains(pkt, []byte("Core.Supports.Set")) && bytes.Contains(pkt, []byte(`"Char.Meta 1"`)) {
			sawMetaSupport = true
		}
	}
	if !sawMetaSupport {
		t.Fatalf("expected Core.Supports.Set to include Char.Meta 1")
	}

	sent = nil
	if err := g.Send(write, "Char.Meta.Get", nil); err != nil {
		t.Fatalf("Send Char.Meta.Get failed: %v", err)
	}
	if len(sent) != 1 || !bytes.Contains(sent[0], []byte("Char.Meta.Get")) {
		t.Fatalf("expected single Char.Meta.Get packet, got %d", len(sent))
	}
}
