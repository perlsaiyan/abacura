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

func TestScrollViewSelectionMultiLineWrappedWordAndLine(t *testing.T) {
	sv := NewScrollView(100)
	sv.SetSize(30, 10)
	sv.Append("\x1b[32mlocal buffs = {\x1b[0m")
	sv.Append("  {name = \"Unholy Aura\", check = true},")
	sv.Append("}")

	// 1. Multi-line drag from row 0 col 6 ("buffs = {") through row 3 col 1 ("}") —
	// row 1 wraps into rows 1 & 2 at width 30, and SelectedText() must seamlessly unwrap it!
	if !sv.StartSelection(6, 0) {
		t.Fatalf("StartSelection returned false")
	}
	sv.UpdateSelection(1, 3)
	if !sv.HasSelection() {
		t.Fatalf("expected active selection")
	}
	got := sv.SelectedText()
	want := "buffs = {\n  {name = \"Unholy Aura\", check = true},\n}"
	if got != want {
		t.Fatalf("SelectedText() = %q, want %q", got, want)
	}

	// Verify rendered View() injects selection ANSI highlight without corrupting lines.
	view := sv.View()
	if !strings.Contains(view, "\x1b[38;2;24;24;37;48;2;180;190;254m") {
		t.Fatalf("expected selection highlight ANSI in View(), got:\n%s", view)
	}

	// 2. Selection stays anchored to the exact text even when new lines arrive!
	sv.Append("new combat line")
	if gotAfter := sv.SelectedText(); gotAfter != want {
		t.Fatalf("selection shifted after Append: got %q, want %q", gotAfter, want)
	}

	// 3. Reverse drag (bottom-to-top, right-to-left) works identically.
	sv.StartSelection(11, 0)
	sv.UpdateSelection(6, 0)
	if gotRev := sv.SelectedText(); gotRev != "buffs" {
		t.Fatalf("reverse drag SelectedText() = %q, want %q", gotRev, "buffs")
	}

	// 4. Double-click selects word cleanly.
	if !sv.SelectWordAt(8, 0) {
		t.Fatalf("SelectWordAt returned false")
	}
	if gotWord := sv.SelectedText(); gotWord != "buffs" {
		t.Fatalf("SelectWordAt = %q, want %q", gotWord, "buffs")
	}

	// 5. Triple-click selects the entire unwrapped logical line!
	if !sv.SelectLineAt(1) {
		t.Fatalf("SelectLineAt returned false")
	}
	if gotLine := sv.SelectedText(); gotLine != "  {name = \"Unholy Aura\", check = true}," {
		t.Fatalf("SelectLineAt = %q, want full unwrapped line", gotLine)
	}

	sv.ClearSelection()
	if sv.HasSelection() || sv.SelectedText() != "" {
		t.Fatalf("expected selection cleared")
	}
}
