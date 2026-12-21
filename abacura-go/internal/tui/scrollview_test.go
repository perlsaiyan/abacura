package tui

import (
	"fmt"
	"strings"
	"testing"
)

func TestFixDarkBlackANSI(t *testing.T) {
	// Classic MUD bold-black (1;30m) header and brackets must remap to readable gray.
	in := "\x1b[1;30m Name            Order       Class Lvl\x1b[0m"
	got := fixDarkBlackANSI(in)
	if strings.Contains(got, ";30m") {
		t.Fatalf("expected 1;30m remapped to readable gray, got %q", got)
	}
	if !strings.Contains(got, "38;2;138;152;188") {
		t.Fatalf("expected bright-black RGB remap, got %q", got)
	}

	// Plain black on bright background (30;47m) must remain untouched for contrast!
	blackOnWhite := "\x1b[30;47mBlack on White\x1b[0m"
	if got2 := fixDarkBlackANSI(blackOnWhite); got2 != blackOnWhite {
		t.Fatalf("expected black-on-white untouched, got %q", got2)
	}

	// Extended 256-color index 30 (38;5;30m = teal) must NOT be rewritten!
	teal := "\x1b[38;5;30mTeal Text\x1b[0m"
	if got3 := fixDarkBlackANSI(teal); got3 != teal {
		t.Fatalf("expected 256-color index 30 untouched, got %q", got3)
	}
}

func BenchmarkScrollView10kLines(b *testing.B) {
	sv := NewScrollView(10000)
	sv.SetSize(100, 35)
	for i := 0; i < 10000; i++ {
		sv.Append(fmt.Sprintf("\x1b[32mLine %05d: A fierce goblin strikes you for %d damage!\x1b[0m", i, i%40))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sv.Append("\x1b[31mNew incoming combat line during 10k-line scrollback!\x1b[0m")
		_ = sv.View()
	}
}
