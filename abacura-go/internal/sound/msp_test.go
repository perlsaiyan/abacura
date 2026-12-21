package sound

import "testing"

func TestParseMSP(t *testing.T) {
	if f, ok := ParseMSP("!!SOUND(sword_hit.wav V=80)"); !ok || f != "sword_hit.wav" {
		t.Fatalf("ParseMSP = (%q, %v), want (sword_hit.wav, true)", f, ok)
	}
	if _, ok := ParseMSP("!!SOUND(Off)"); ok {
		t.Fatalf("expected Off to be ignored")
	}
	if _, ok := ParseMSP("Regular MUD line"); ok {
		t.Fatalf("expected non-MSP line to return false")
	}
}
