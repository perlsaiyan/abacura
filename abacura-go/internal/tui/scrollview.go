package tui

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

type wrappedEntry struct {
	raw        string
	wrapWidth  int
	visualRows []string
}

// ScrollPos identifies a visual cell inside a ScrollView anchored to a logical
// entry so active selections remain locked to the exact text even as new lines
// arrive or the viewport scrolls.
type ScrollPos struct {
	Entry  int // index into entries
	SubRow int // wrapped visual row within entries[Entry]
	Col    int // 0-based visual cell column (inclusive start / exclusive end)
}

type visibleRow struct {
	entryIdx int
	subRow   int
	raw      string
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

	selActive bool
	selAnchor ScrollPos
	selFocus  ScrollPos

	splitScrollback bool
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

// SetSplitScrollback enables automatic split-pane scrollback: whenever the user
// scrolls up (offsetFromEnd > 0) and the viewport is tall enough, the top portion
// stays frozen on scrollback history while a live tail streams at the bottom.
func (sv *ScrollView) SetSplitScrollback(on bool) {
	sv.splitScrollback = on
}

// SplitScrollbackEnabled reports whether automatic split-scrollback is enabled.
func (sv *ScrollView) SplitScrollbackEnabled() bool { return sv.splitScrollback }

// IsSplitActive reports whether the viewport is currently rendering split-scrollback.
func (sv *ScrollView) IsSplitActive() bool {
	_, liveH := sv.SplitHeights()
	return liveH > 0
}

// SplitHeights returns (topScrollbackHeight, liveTailHeight).
// When not split (pinned to bottom, disabled, or viewport too short), returns (sv.height, 0).
// When split, row index `topH` is the 1-line divider bar, so topH + 1 + liveH == sv.height.
func (sv *ScrollView) SplitHeights() (topH, liveH int) {
	if !sv.splitScrollback || sv.offsetFromEnd <= 0 || sv.height < 10 {
		return sv.height, 0
	}
	liveH = clampInt(sv.height*3/10, 4, 10)
	topH = sv.height - 1 - liveH
	if topH < 4 {
		return sv.height, 0
	}
	return topH, liveH
}

// IsDividerRow reports whether viewport-local row y is the split-scrollback divider bar.
func (sv *ScrollView) IsDividerRow(row int) bool {
	topH, liveH := sv.SplitHeights()
	return liveH > 0 && row == topH
}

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
		if sv.selActive {
			sv.selAnchor.Entry -= drop
			sv.selFocus.Entry -= drop
			if sv.selAnchor.Entry < 0 || sv.selFocus.Entry < 0 {
				sv.ClearSelection()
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
	sv.ClearSelection()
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

func (sv *ScrollView) PageUp() {
	if topH, liveH := sv.SplitHeights(); liveH > 0 {
		sv.ScrollUp(max(1, topH-2))
		return
	}
	// When entering split-scrollback from the bottom, step by the upcoming top pane height.
	if sv.splitScrollback && sv.height >= 10 {
		liveH := clampInt(sv.height*3/10, 4, 10)
		topH := sv.height - 1 - liveH
		sv.ScrollUp(max(1, topH-2))
		return
	}
	sv.ScrollUp(max(1, sv.height-2))
}

func (sv *ScrollView) PageDown() {
	if topH, liveH := sv.SplitHeights(); liveH > 0 {
		sv.ScrollDown(max(1, topH-2))
		return
	}
	sv.ScrollDown(max(1, sv.height-2))
}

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
	var targetOff int
	if sv.splitScrollback && sv.height >= 10 {
		liveH := clampInt(sv.height*3/10, 4, 10)
		topH := sv.height - 1 - liveH
		if rowsBelow < liveH {
			// Match is already visible in the live tail at the bottom.
			targetOff = 0
		} else {
			targetOff = rowsBelow - liveH - topH/2
			if targetOff < 1 {
				targetOff = 1
			}
		}
	} else {
		targetOff = rowsBelow - sv.height/2
		if targetOff < 0 {
			targetOff = 0
		}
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
	// When split-scrollback is active, topH + liveH == sv.height - 1 (1 row is the divider),
	// and top pane starts at offset = liveH + offsetFromEnd.
	visRows := sv.height
	if sv.splitScrollback && sv.height >= 10 {
		visRows = sv.height - 1
	}
	if total <= visRows {
		return 0
	}
	return total - visRows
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

// visibleRowsAt collects up to `height` visual rows ending `skip` rows from the end
// of history, returned in top-to-bottom chronological order.
func (sv *ScrollView) visibleRowsAt(skip, height int) []visibleRow {
	if sv.width <= 0 || height <= 0 || len(sv.entries) == 0 {
		return nil
	}
	if skip < 0 {
		skip = 0
	}
	collected := make([]visibleRow, 0, height)

	for i := len(sv.entries) - 1; i >= 0 && len(collected) < height; i-- {
		sv.ensureWrapped(&sv.entries[i])
		rows := sv.entries[i].visualRows
		if skip >= len(rows) {
			skip -= len(rows)
			continue
		}
		end := len(rows) - skip
		skip = 0
		for j := end - 1; j >= 0 && len(collected) < height; j-- {
			collected = append(collected, visibleRow{
				entryIdx: i,
				subRow:   j,
				raw:      rows[j],
			})
		}
	}

	// Reverse so oldest visible row is at index 0 (top of slice).
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	return collected
}

// visibleRows collects the exact visual rows currently displayed in the viewport
// in top-to-bottom order (when unsplit).
func (sv *ScrollView) visibleRows() []visibleRow {
	return sv.visibleRowsAt(sv.offsetFromEnd, sv.height)
}

// rowAtViewport resolves a viewport-local row index to its visibleRow (handling both
// unsplit and split-scrollback modes). Returns ok=false on the divider row or empty rows.
func (sv *ScrollView) rowAtViewport(row int) (visibleRow, []visibleRow, int, bool) {
	topH, liveH := sv.SplitHeights()
	if liveH == 0 {
		rows := sv.visibleRowsAt(sv.offsetFromEnd, sv.height)
		if len(rows) == 0 {
			return visibleRow{}, nil, 0, false
		}
		if row < 0 {
			row = 0
		}
		if row >= len(rows) {
			return rows[len(rows)-1], rows, len(rows) - 1, false
		}
		return rows[row], rows, row, true
	}
	if row == topH {
		return visibleRow{}, nil, 0, false
	}
	if row < topH {
		rows := sv.visibleRowsAt(sv.offsetFromEnd+liveH, topH)
		if len(rows) == 0 {
			return visibleRow{}, nil, 0, false
		}
		if row < 0 {
			row = 0
		}
		if row >= len(rows) {
			return rows[len(rows)-1], rows, len(rows) - 1, false
		}
		return rows[row], rows, row, true
	}
	subRow := row - topH - 1
	rows := sv.visibleRowsAt(0, liveH)
	if len(rows) == 0 {
		return visibleRow{}, nil, 0, false
	}
	if subRow < 0 {
		subRow = 0
	}
	if subRow >= len(rows) {
		return rows[len(rows)-1], rows, len(rows) - 1, false
	}
	return rows[subRow], rows, subRow, true
}

func posLess(a, b ScrollPos) bool {
	if a.Entry != b.Entry {
		return a.Entry < b.Entry
	}
	if a.SubRow != b.SubRow {
		return a.SubRow < b.SubRow
	}
	return a.Col < b.Col
}

func (sv *ScrollView) orderedSelection() (ScrollPos, ScrollPos) {
	if posLess(sv.selFocus, sv.selAnchor) {
		return sv.selFocus, sv.selAnchor
	}
	return sv.selAnchor, sv.selFocus
}

func (sv *ScrollView) posAt(col, row int) (ScrollPos, bool) {
	if sv.IsDividerRow(row) {
		// Clamp divider drag cleanly to the bottom of the top scrollback section.
		row = row - 1
	}
	vr, rows, _, exact := sv.rowAtViewport(row)
	if len(rows) == 0 {
		return ScrollPos{}, false
	}
	if !exact {
		return ScrollPos{
			Entry:  vr.entryIdx,
			SubRow: vr.subRow,
			Col:    ansi.StringWidth(vr.raw),
		}, true
	}
	if col < 0 {
		col = 0
	}
	rowW := ansi.StringWidth(vr.raw)
	if col > rowW {
		col = rowW
	}
	return ScrollPos{Entry: vr.entryIdx, SubRow: vr.subRow, Col: col}, true
}

// StartSelection begins a mouse drag text selection at viewport-local (col, row).
func (sv *ScrollView) StartSelection(col, row int) bool {
	if sv.IsDividerRow(row) {
		sv.ClearSelection()
		return false
	}
	pos, ok := sv.posAt(col, row)
	if !ok {
		sv.ClearSelection()
		return false
	}
	sv.selActive = true
	sv.selAnchor = pos
	sv.selFocus = pos
	return true
}

// UpdateSelection extends the active drag selection to viewport-local (col, row).
func (sv *ScrollView) UpdateSelection(col, row int) {
	if !sv.selActive {
		return
	}
	pos, ok := sv.posAt(col, row)
	if !ok {
		return
	}
	sv.selFocus = pos
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' || r == ':' || r == '/'
}

// SelectWordAt selects the contiguous word under viewport-local (col, row) (for double-click).
func (sv *ScrollView) SelectWordAt(col, row int) bool {
	vr, _, _, exact := sv.rowAtViewport(row)
	if !exact {
		sv.ClearSelection()
		return false
	}
	plain := ansi.Strip(vr.raw)
	if plain == "" {
		sv.ClearSelection()
		return false
	}

	type cellSpan struct {
		r     rune
		start int
		end   int
	}
	var cells []cellSpan
	cx := 0
	for _, r := range plain {
		w := ansi.StringWidth(string(r))
		if w <= 0 {
			w = 1
		}
		cells = append(cells, cellSpan{r: r, start: cx, end: cx + w})
		cx += w
	}
	if len(cells) == 0 {
		sv.ClearSelection()
		return false
	}

	hit := len(cells) - 1
	for i, c := range cells {
		if col < c.end {
			hit = i
			break
		}
	}
	targetWord := isWordRune(cells[hit].r)
	l, r := hit, hit
	for l > 0 && isWordRune(cells[l-1].r) == targetWord && (!unicode.IsSpace(cells[l-1].r) || unicode.IsSpace(cells[hit].r)) {
		l--
	}
	for r+1 < len(cells) && isWordRune(cells[r+1].r) == targetWord && (!unicode.IsSpace(cells[r+1].r) || unicode.IsSpace(cells[hit].r)) {
		r++
	}
	sv.selActive = true
	sv.selAnchor = ScrollPos{Entry: vr.entryIdx, SubRow: vr.subRow, Col: cells[l].start}
	sv.selFocus = ScrollPos{Entry: vr.entryIdx, SubRow: vr.subRow, Col: cells[r].end}
	return sv.HasSelection()
}

// SelectLineAt selects the full logical unwrapped entry at viewport-local row (for triple-click).
func (sv *ScrollView) SelectLineAt(row int) bool {
	vr, _, _, exact := sv.rowAtViewport(row)
	if !exact {
		sv.ClearSelection()
		return false
	}
	entryIdx := vr.entryIdx
	if entryIdx < 0 || entryIdx >= len(sv.entries) {
		sv.ClearSelection()
		return false
	}
	sv.ensureWrapped(&sv.entries[entryIdx])
	lastSub := len(sv.entries[entryIdx].visualRows) - 1
	if lastSub < 0 {
		sv.ClearSelection()
		return false
	}
	lastW := ansi.StringWidth(sv.entries[entryIdx].visualRows[lastSub])
	sv.selActive = true
	sv.selAnchor = ScrollPos{Entry: entryIdx, SubRow: 0, Col: 0}
	sv.selFocus = ScrollPos{Entry: entryIdx, SubRow: lastSub, Col: lastW}
	return sv.HasSelection()
}

// ClearSelection dismisses any active mouse selection highlight.
func (sv *ScrollView) ClearSelection() {
	sv.selActive = false
	sv.selAnchor = ScrollPos{}
	sv.selFocus = ScrollPos{}
}

// HasSelection reports whether a non-empty text span is currently selected.
func (sv *ScrollView) HasSelection() bool {
	return sv.selActive && sv.selAnchor != sv.selFocus
}

// SelectedText returns the plain (ANSI-stripped) text inside the current selection.
// Wrapped visual rows belonging to the same logical entry are seamlessly unwrapped,
// while separate logical entries are joined with newlines and right-trimmed.
func (sv *ScrollView) SelectedText() string {
	if !sv.HasSelection() || len(sv.entries) == 0 {
		return ""
	}
	start, end := sv.orderedSelection()
	if start.Entry < 0 {
		start.Entry = 0
	}
	if end.Entry >= len(sv.entries) {
		end.Entry = len(sv.entries) - 1
	}

	var lines []string
	for ei := start.Entry; ei <= end.Entry; ei++ {
		sv.ensureWrapped(&sv.entries[ei])
		vrows := sv.entries[ei].visualRows
		if len(vrows) == 0 {
			lines = append(lines, "")
			continue
		}
		firstSub := 0
		if ei == start.Entry {
			firstSub = clampInt(start.SubRow, 0, len(vrows)-1)
		}
		lastSub := len(vrows) - 1
		if ei == end.Entry {
			lastSub = clampInt(end.SubRow, 0, len(vrows)-1)
		}

		plainRaw := ansi.Strip(sv.entries[ei].raw)
		var entryBuf strings.Builder
		for sr := firstSub; sr <= lastSub; sr++ {
			rowPlain := ansi.Strip(vrows[sr])
			rowW := ansi.StringWidth(rowPlain)
			c0 := 0
			c1 := rowW
			if ei == start.Entry && sr == start.SubRow {
				c0 = clampInt(start.Col, 0, rowW)
			}
			if ei == end.Entry && sr == end.SubRow {
				c1 = clampInt(end.Col, 0, rowW)
			}
			if c1 < c0 {
				c1 = c0
			}
			frag := ansi.Cut(rowPlain, c0, c1)
			if sr > firstSub && entryBuf.Len() > 0 && frag != "" {
				prev := entryBuf.String()
				// Re-insert the single space stripped by word-wrapping when the original
				// logical line had whitespace at this wrap boundary (preserving unbroken URLs/words).
				if !strings.HasSuffix(prev, " ") && !strings.HasPrefix(frag, " ") {
					probePrev := prev
					if len(probePrev) > 24 {
						probePrev = probePrev[len(probePrev)-24:]
					}
					probeFrag := frag
					if len(probeFrag) > 24 {
						probeFrag = probeFrag[:24]
					}
					if strings.Contains(plainRaw, probePrev+" "+probeFrag) {
						entryBuf.WriteByte(' ')
					}
				}
			}
			entryBuf.WriteString(frag)
		}
		lines = append(lines, strings.TrimRight(entryBuf.String(), " "))
	}
	return strings.Join(lines, "\n")
}

// highlightSelectionRow overlays a high-contrast pane-local selection highlight onto [c0, c1)
// while preserving ANSI styling outside the selected span.
func highlightSelectionRow(row string, c0, c1, viewWidth int, extendToEdge bool) string {
	rowW := ansi.StringWidth(row)
	if c0 < 0 {
		c0 = 0
	}
	if extendToEdge {
		c1 = max(rowW, viewWidth)
	} else if c1 > rowW {
		c1 = rowW
	}
	if c1 <= c0 {
		return row
	}
	const selOpen = "\x1b[38;2;24;24;37;48;2;180;190;254m"
	const selClose = "\x1b[0m"

	prefix := ""
	if c0 > 0 {
		prefix = ansi.Cut(row, 0, min(c0, rowW))
		if c0 > rowW {
			prefix += strings.Repeat(" ", c0-rowW)
		}
	}
	selText := ansi.Strip(ansi.Cut(row, min(c0, rowW), min(c1, rowW)))
	if extendToEdge && c1 > rowW {
		pad := c1 - max(c0, rowW)
		if pad > 0 {
			selText += strings.Repeat(" ", pad)
		}
	}
	suffix := ""
	if c1 < rowW {
		suffix = ansi.Cut(row, c1, rowW)
	}
	return prefix + selOpen + selText + selClose + suffix
}

func (sv *ScrollView) renderRows(vrows []visibleRow, targetHeight int, activeMatchEntry int, hasSel bool, selStart, selEnd ScrollPos) []string {
	out := make([]string, 0, targetHeight)
	for _, vr := range vrows {
		row := vr.raw
		if sv.searchRe != nil {
			row = highlightSearchRow(row, sv.searchRe, vr.entryIdx == activeMatchEntry)
		}
		if hasSel {
			rowStartPos := ScrollPos{Entry: vr.entryIdx, SubRow: vr.subRow, Col: 0}
			rowEndPos := ScrollPos{Entry: vr.entryIdx, SubRow: vr.subRow, Col: max(sv.width, ansi.StringWidth(row)) + 1}
			if !posLess(rowEndPos, selStart) && !posLess(selEnd, rowStartPos) {
				c0 := 0
				c1 := ansi.StringWidth(row)
				extend := false
				sameStart := vr.entryIdx == selStart.Entry && vr.subRow == selStart.SubRow
				sameEnd := vr.entryIdx == selEnd.Entry && vr.subRow == selEnd.SubRow
				if sameStart && sameEnd {
					c0 = selStart.Col
					c1 = selEnd.Col
				} else if sameStart {
					c0 = selStart.Col
					extend = true
				} else if sameEnd {
					c0 = 0
					c1 = selEnd.Col
				} else {
					c0 = 0
					extend = true
				}
				row = highlightSelectionRow(row, c0, c1, sv.width, extend)
			}
		}
		out = append(out, row)
	}
	for len(out) < targetHeight {
		out = append(out, "")
	}
	return out
}

func (sv *ScrollView) renderSplitDivider() string {
	label := fmt.Sprintf(" ↑ SCROLLBACK (%d%%) · ↓ LIVE · Esc / End / Click to return ", sv.ScrollPercent())
	lw := ansi.StringWidth(label)
	var line string
	if lw >= sv.width {
		line = ansi.Cut(label, 0, sv.width)
	} else {
		left := (sv.width - lw) / 2
		right := sv.width - lw - left
		line = strings.Repeat("─", left) + label + strings.Repeat("─", right)
	}
	return "\x1b[1;38;2;249;226;175;48;2;49;50;68m" + line + "\x1b[0m"
}

// View renders exactly sv.height rows in O(sv.height + sv.offsetFromEnd) time.
// When split-scrollback is enabled and offsetFromEnd > 0, renders scrollback history
// in the top pane, a clickable divider bar, and the live tail at the bottom.
func (sv *ScrollView) View() string {
	if sv.width <= 0 || sv.height <= 0 {
		return ""
	}
	if len(sv.entries) == 0 {
		return strings.Repeat("\n", sv.height-1)
	}

	activeMatchEntry := -1
	if sv.searchRe != nil && sv.searchCursor >= 0 && sv.searchCursor < len(sv.searchMatches) {
		activeMatchEntry = sv.searchMatches[sv.searchCursor]
	}

	hasSel := sv.HasSelection()
	var selStart, selEnd ScrollPos
	if hasSel {
		selStart, selEnd = sv.orderedSelection()
	}

	topH, liveH := sv.SplitHeights()
	if liveH > 0 {
		topRows := sv.renderRows(sv.visibleRowsAt(sv.offsetFromEnd+liveH, topH), topH, activeMatchEntry, hasSel, selStart, selEnd)
		liveRows := sv.renderRows(sv.visibleRowsAt(0, liveH), liveH, activeMatchEntry, hasSel, selStart, selEnd)
		collected := make([]string, 0, sv.height)
		collected = append(collected, topRows...)
		collected = append(collected, sv.renderSplitDivider())
		collected = append(collected, liveRows...)
		return strings.Join(collected, "\n")
	}

	vrows := sv.visibleRowsAt(sv.offsetFromEnd, sv.height)
	collected := sv.renderRows(vrows, sv.height, activeMatchEntry, hasSel, selStart, selEnd)
	return strings.Join(collected, "\n")
}
