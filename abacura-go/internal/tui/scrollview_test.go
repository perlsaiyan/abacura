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

func TestScrollViewSearchSubstringRegexAndNavigation(t *testing.T) {
	sv := NewScrollView(100)
	sv.SetSize(80, 5)
	for i := 0; i < 30; i++ {
		if i == 3 {
			sv.Append("\x1b[32mYou extract some divine bone from a huskarl.\x1b[0m")
		} else if i == 15 {
			sv.Append("\x1b[33mYou extract some flawless bone from a pikeman.\x1b[0m")
		} else if i == 25 {
			sv.Append("You extract some divine bone from a berserker.")
		} else {
			sv.Append(fmt.Sprintf("filler line %d", i))
		}
	}

	// Substring search (case-insensitive) lands on most recent match (2/2).
	n, errMsg := sv.SetSearch("DIVINE")
	if errMsg != "" || n != 2 {
		t.Fatalf("SetSearch(DIVINE) = (%d, %q), want (2, '')", n, errMsg)
	}
	cur, tot, _ := sv.SearchStatus()
	if cur != 2 || tot != 2 {
		t.Fatalf("SearchStatus = (%d, %d), want (2, 2)", cur, tot)
	}
	view := sv.View()
	if !strings.Contains(view, "berserker") || !strings.Contains(view, "\x1b[1;30;43mdivine\x1b[0m") {
		t.Fatalf("expected active match highlight on berserker line, got:\n%s", view)
	}

	// PrevMatch jumps upward to older match (1/2, huskarl).
	if !sv.PrevMatch() {
		t.Fatalf("PrevMatch returned false")
	}
	cur, tot, _ = sv.SearchStatus()
	if cur != 1 || tot != 2 {
		t.Fatalf("after PrevMatch status = (%d, %d), want (1, 2)", cur, tot)
	}
	if !strings.Contains(sv.View(), "huskarl") {
		t.Fatalf("expected viewport scrolled to huskarl match, got:\n%s", sv.View())
	}

	// Regex mode `/divine|flawless/` finds all 3!
	n, errMsg = sv.SetSearch("/divine|flawless/")
	if errMsg != "" || n != 3 {
		t.Fatalf("SetSearch regex = (%d, %q), want (3, '')", n, errMsg)
	}

	// Invalid regex reports error cleanly without panicking.
	n, errMsg = sv.SetSearch("/[unclosed/")
	if errMsg == "" || n != 0 {
		t.Fatalf("expected invalid regex error, got (%d, %q)", n, errMsg)
	}

	sv.ClearSearch()
	if cur, tot, _ := sv.SearchStatus(); cur != 0 || tot != 0 {
		t.Fatalf("expected cleared search status, got (%d, %d)", cur, tot)
	}
}
