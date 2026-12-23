package tui

import (
	"regexp"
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

	searchQuery   string
	searchRe      *regexp.Regexp
	searchErr     string
	searchMatches []int // chronological entry indices matching searchRe
	searchCursor  int   // index into searchMatches (-1 when none)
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
		if len(sv.searchMatches) > 0 {
			kept := sv.searchMatches[:0]
			for _, idx := range sv.searchMatches {
				if idx >= drop {
					kept = append(kept, idx-drop)
				}
			}
			sv.searchMatches = kept
			if sv.searchCursor >= len(sv.searchMatches) {
				sv.searchCursor = len(sv.searchMatches) - 1
			}
		}
	}
	if sv.searchRe != nil && sv.searchRe.MatchString(ansi.Strip(raw)) {
		sv.searchMatches = append(sv.searchMatches, len(sv.entries)-1)
		if sv.searchCursor < 0 {
			sv.searchCursor = len(sv.searchMatches) - 1
		}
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

// SetSearch filters scrollback by case-insensitive substring or `/regex/` (when wrapped in slashes),
// jumping immediately to the most recent match.
func (sv *ScrollView) SetSearch(query string) (int, string) {
	sv.searchQuery = query
	sv.searchErr = ""
	sv.searchMatches = nil
	sv.searchCursor = -1
	sv.searchRe = nil

	q := strings.TrimSpace(query)
	if q == "" {
		return 0, ""
	}
	var pat string
	if len(q) >= 2 && strings.HasPrefix(q, "/") && strings.HasSuffix(q, "/") {
		pat = "(?i)" + q[1:len(q)-1]
	} else {
		pat = "(?i)" + regexp.QuoteMeta(q)
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		sv.searchErr = err.Error()
		return 0, sv.searchErr
	}
	sv.searchRe = re
	for i := range sv.entries {
		if re.MatchString(ansi.Strip(sv.entries[i].raw)) {
			sv.searchMatches = append(sv.searchMatches, i)
		}
	}
	if len(sv.searchMatches) > 0 {
		sv.searchCursor = len(sv.searchMatches) - 1
		sv.scrollToEntry(sv.searchMatches[sv.searchCursor])
	}
	return len(sv.searchMatches), ""
}

// ClearSearch clears active search highlights without resetting the current scroll position.
func (sv *ScrollView) ClearSearch() {
	sv.searchQuery = ""
	sv.searchRe = nil
	sv.searchErr = ""
	sv.searchMatches = nil
	sv.searchCursor = -1
}

// PrevMatch jumps upward (older in scrollback) to the previous matching line, wrapping around.
func (sv *ScrollView) PrevMatch() bool {
	if len(sv.searchMatches) == 0 {
		return false
	}
	if sv.searchCursor <= 0 {
		sv.searchCursor = len(sv.searchMatches) - 1
	} else {
		sv.searchCursor--
	}
	sv.scrollToEntry(sv.searchMatches[sv.searchCursor])
	return true
}

// NextMatch jumps downward (newer in scrollback) to the next matching line, wrapping around.
func (sv *ScrollView) NextMatch() bool {
	if len(sv.searchMatches) == 0 {
		return false
	}
	sv.searchCursor = (sv.searchCursor + 1) % len(sv.searchMatches)
	sv.scrollToEntry(sv.searchMatches[sv.searchCursor])
	return true
}

// SearchStatus returns (1-based current match, total matches, regex error).
func (sv *ScrollView) SearchStatus() (current, total int, errMsg string) {
	total = len(sv.searchMatches)
	if total > 0 && sv.searchCursor >= 0 && sv.searchCursor < total {
		current = sv.searchCursor + 1
	}
	return current, total, sv.searchErr
}

// SearchQuery returns the active search query string.
func (sv *ScrollView) SearchQuery() string { return sv.searchQuery }

func (sv *ScrollView) scrollToEntry(entryIdx int) {
	if entryIdx < 0 || entryIdx >= len(sv.entries) || sv.height <= 0 {
		return
	}
	rowsBelow := 0
	for i := entryIdx + 1; i < len(sv.entries); i++ {
		sv.ensureWrapped(&sv.entries[i])
		rowsBelow += len(sv.entries[i].visualRows)
	}
	sv.ensureWrapped(&sv.entries[entryIdx])
	targetOff := rowsBelow - sv.height/2
	if targetOff < 0 {
		targetOff = 0
	}
	maxOff := sv.maxOffset()
	if targetOff > maxOff {
		targetOff = maxOff
	}
	sv.offsetFromEnd = targetOff
}

func highlightSearchRow(row string, re *regexp.Regexp, active bool) string {
	plain := ansi.Strip(row)
	locs := re.FindAllStringIndex(plain, -1)
	if len(locs) == 0 {
		return row
	}
	openSeq := "\x1b[30;48;5;222m" // soft amber highlight for non-active matches
	if active {
		openSeq = "\x1b[1;30;43m" // bold black-on-yellow for current focused match
	}
	var b strings.Builder
	b.Grow(len(plain) + len(locs)*20)
	prev := 0
	for _, loc := range locs {
		b.WriteString(plain[prev:loc[0]])
		b.WriteString(openSeq)
		b.WriteString(plain[loc[0]:loc[1]])
		b.WriteString("\x1b[0m")
		prev = loc[1]
	}
	b.WriteString(plain[prev:])
	return b.String()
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
	display := fixDarkBlackANSI(e.raw)
	// Fast path: if visible width already fits (no wrap needed), skip ansi.Wrap!
	if ansi.StringWidth(display) <= sv.width {
		e.visualRows = []string{display}
		return
	}
	wrapped := ansi.Wrap(display, sv.width, "")
	e.visualRows = strings.Split(wrapped, "\n")
	if len(e.visualRows) == 0 {
		e.visualRows = []string{""}
	}
}

// fixDarkBlackANSI remaps classic MUD ANSI black / bold-black foregrounds (\x1b[1;30m, \x1b[30m)
// to readable cool-gray TrueColor shades when no bright background color is active.
// Many modern terminal themes map ANSI color 0 to the dark background and disable bold-is-bright,
// making classic MUD dark-gray headers and brackets completely invisible.
func fixDarkBlackANSI(raw string) string {
	if !strings.Contains(raw, "\x1b[") || !strings.Contains(raw, "30") {
		return raw
	}

	var b strings.Builder
	b.Grow(len(raw) + 32)
	hasBrightBG := false
	isBold := false

	i := 0
	for i < len(raw) {
		esc := strings.Index(raw[i:], "\x1b[")
		if esc < 0 {
			b.WriteString(raw[i:])
			break
		}
		b.WriteString(raw[i : i+esc])
		i += esc

		// Scan CSI sequence terminator (0x40..0x7E).
		j := i + 2
		for j < len(raw) && (raw[j] < 0x40 || raw[j] > 0x7e) {
			j++
		}
		if j >= len(raw) {
			b.WriteString(raw[i:])
			break
		}
		if raw[j] != 'm' {
			b.WriteString(raw[i : j+1])
			i = j + 1
			continue
		}

		paramsStr := raw[i+2 : j]
		if paramsStr == "" {
			hasBrightBG = false
			isBold = false
			b.WriteString(raw[i : j+1])
			i = j + 1
			continue
		}

		parts := strings.Split(paramsStr, ";")
		// Pass 1: inspect bold & background state within this SGR sequence.
		seqBrightBG := hasBrightBG
		seqBold := isBold
		hasFGBlack := false
		for k := 0; k < len(parts); k++ {
			p := parts[k]
			switch p {
			case "", "0":
				seqBrightBG = false
				seqBold = false
			case "1":
				seqBold = true
			case "22":
				seqBold = false
			case "30":
				hasFGBlack = true
			case "40", "49":
				seqBrightBG = false
			case "41", "42", "43", "44", "45", "46", "47",
				"100", "101", "102", "103", "104", "105", "106", "107":
				seqBrightBG = true
			case "38", "48":
				isBG := p == "48"
				if k+1 < len(parts) && parts[k+1] == "5" && k+2 < len(parts) {
					if isBG {
						seqBrightBG = parts[k+2] != "0" && parts[k+2] != "16"
					}
					k += 2
				} else if k+1 < len(parts) && parts[k+1] == "2" && k+4 < len(parts) {
					if isBG {
						seqBrightBG = true
					}
					k += 4
				}
			}
		}

		hasBrightBG = seqBrightBG
		isBold = seqBold

		if !hasFGBlack || seqBrightBG {
			b.WriteString(raw[i : j+1])
			i = j + 1
			continue
		}

		// Pass 2: rewrite foreground `30` (skipping extended 38/48 sub-arguments).
		replacement := "38;2;112;124;158" // readable dim gray on dark backgrounds
		if seqBold {
			replacement = "38;2;138;152;188" // crisp bright-black / steel gray for classic 1;30m
		}
		outParts := make([]string, 0, len(parts)+4)
		for k := 0; k < len(parts); k++ {
			p := parts[k]
			if p == "38" || p == "48" {
				if k+1 < len(parts) && parts[k+1] == "5" && k+2 < len(parts) {
					outParts = append(outParts, parts[k], parts[k+1], parts[k+2])
					k += 2
					continue
				}
				if k+1 < len(parts) && parts[k+1] == "2" && k+4 < len(parts) {
					outParts = append(outParts, parts[k], parts[k+1], parts[k+2], parts[k+3], parts[k+4])
					k += 4
					continue
				}
			}
			if p == "30" {
				outParts = append(outParts, replacement)
			} else {
				outParts = append(outParts, p)
			}
		}
		b.WriteString("\x1b[")
		b.WriteString(strings.Join(outParts, ";"))
		b.WriteByte('m')
		i = j + 1
	}
	return b.String()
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

	activeMatchEntry := -1
	if sv.searchRe != nil && sv.searchCursor >= 0 && sv.searchCursor < len(sv.searchMatches) {
		activeMatchEntry = sv.searchMatches[sv.searchCursor]
	}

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
			row := rows[j]
			if sv.searchRe != nil {
				row = highlightSearchRow(row, sv.searchRe, i == activeMatchEntry)
			}
			collected = append(collected, row)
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
