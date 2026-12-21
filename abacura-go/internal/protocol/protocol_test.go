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
