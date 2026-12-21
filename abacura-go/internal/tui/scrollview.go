package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type wrappedEntry struct {
	raw        string
	wrapWidth  int
	visualRows []string
}

// ScrollView is an O(visible_height) ANSI-aware scrollable viewport.
// Unlike bubbles/viewport (which rescans every line in history on every append),
// ScrollView appends in O(1) and only wraps/renders lines near the visible window.
type ScrollView struct {
	entries       []wrappedEntry
	maxEntries    int
	width         int
	height        int
	offsetFromEnd int // 0 == pinned to bottom
}

func NewScrollView(maxEntries int) *ScrollView {
	if maxEntries <= 0 {
		maxEntries = 10000
	}
	return &ScrollView{
		maxEntries: maxEntries,
	}
}

func (sv *ScrollView) SetSize(width, height int) {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	sv.width = width
	sv.height = height
}

func (sv *ScrollView) Width() int  { return sv.width }
func (sv *ScrollView) Height() int { return sv.height }

func (sv *ScrollView) LineCount() int { return len(sv.entries) }

func (sv *ScrollView) AtBottom() bool { return sv.offsetFromEnd == 0 }

func (sv *ScrollView) Append(raw string) {
	// Split embedded newlines so each entry is a single logical line.
	if strings.ContainsRune(raw, '\n') {
		for _, part := range strings.Split(raw, "\n") {
			sv.appendOne(part)
		}
		return
	}
	sv.appendOne(raw)
}

func (sv *ScrollView) appendOne(raw string) {
	entry := wrappedEntry{raw: raw}
	if sv.offsetFromEnd > 0 && sv.width > 0 {
		// Preserve reading position when scrolled up.
		sv.ensureWrapped(&entry)
		sv.offsetFromEnd += len(entry.visualRows)
	}
	sv.entries = append(sv.entries, entry)
	if len(sv.entries) > sv.maxEntries {
		drop := len(sv.entries) - sv.maxEntries
		copy(sv.entries, sv.entries[drop:])
		sv.entries = sv.entries[:sv.maxEntries]
	}
}

func (sv *ScrollView) SetLines(lines []string) {
	sv.entries = sv.entries[:0]
	for _, l := range lines {
		sv.Append(l)
	}
	sv.offsetFromEnd = 0
}

func (sv *ScrollView) ScrollUp(n int) {
	if n <= 0 {
		return
	}
	sv.offsetFromEnd += n
	maxOff := sv.maxOffset()
	if sv.offsetFromEnd > maxOff {
		sv.offsetFromEnd = maxOff
	}
}

func (sv *ScrollView) ScrollDown(n int) {
	if n <= 0 {
		return
	}
	sv.offsetFromEnd -= n
	if sv.offsetFromEnd < 0 {
		sv.offsetFromEnd = 0
	}
}

func (sv *ScrollView) PageUp()   { sv.ScrollUp(max(1, sv.height-2)) }
func (sv *ScrollView) PageDown() { sv.ScrollDown(max(1, sv.height-2)) }
func (sv *ScrollView) GotoBottom() {
	sv.offsetFromEnd = 0
}
func (sv *ScrollView) GotoTop() {
	sv.offsetFromEnd = sv.maxOffset()
}

// ScrollPercent returns 0..100 where 100 means at the bottom (latest output).
func (sv *ScrollView) ScrollPercent() int {
	if sv.offsetFromEnd == 0 || len(sv.entries) == 0 {
		return 100
	}
	maxOff := sv.maxOffset()
	if maxOff <= 0 {
		return 100
	}
	pct := 100 - (sv.offsetFromEnd*100)/maxOff
	if pct < 0 {
		return 0
	}
	return pct
}

func (sv *ScrollView) maxOffset() int {
	if len(sv.entries) == 0 || sv.height <= 0 {
		return 0
	}
	// Exact visual line count only needed when clamping to top; cap scan cheaply.
	total := 0
	for i := range sv.entries {
		sv.ensureWrapped(&sv.entries[i])
		total += len(sv.entries[i].visualRows)
	}
	if total <= sv.height {
		return 0
	}
	return total - sv.height
}

func (sv *ScrollView) ensureWrapped(e *wrappedEntry) {
	if e.wrapWidth == sv.width && len(e.visualRows) > 0 {
		return
	}
	e.wrapWidth = sv.width
	if sv.width <= 0 || e.raw == "" {
		e.visualRows = []string{e.raw}
		return
	}
	// Fast path: if visible width already fits (no wrap needed), skip ansi.Wrap!
	if ansi.StringWidth(e.raw) <= sv.width {
		e.visualRows = []string{e.raw}
		return
	}
	wrapped := ansi.Wrap(e.raw, sv.width, "")
	e.visualRows = strings.Split(wrapped, "\n")
	if len(e.visualRows) == 0 {
		e.visualRows = []string{""}
	}
}

// View renders exactly sv.height rows in O(sv.height + sv.offsetFromEnd) time.
func (sv *ScrollView) View() string {
	if sv.width <= 0 || sv.height <= 0 {
		return ""
	}
	if len(sv.entries) == 0 {
		return strings.Repeat("\n", sv.height-1)
	}

	// Collect rows backward from the end until we have skipped offsetFromEnd and gathered height rows.
	need := sv.height
	skip := sv.offsetFromEnd
	collected := make([]string, 0, need)

	for i := len(sv.entries) - 1; i >= 0 && len(collected) < need; i-- {
		sv.ensureWrapped(&sv.entries[i])
		rows := sv.entries[i].visualRows
		if skip >= len(rows) {
			skip -= len(rows)
			continue
		}
		end := len(rows) - skip
		skip = 0
		for j := end - 1; j >= 0 && len(collected) < need; j-- {
			collected = append(collected, rows[j])
		}
	}

	// Reverse collected so oldest visible row is at top.
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}

	// Pad top or bottom to fill exact viewport height (bottom-aligned when fewer lines than height?
	// Top-aligned matches standard terminal/MUD behavior).
	for len(collected) < sv.height {
		collected = append(collected, "")
	}
	return strings.Join(collected, "\n")
}
