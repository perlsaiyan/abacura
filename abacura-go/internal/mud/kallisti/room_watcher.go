package kallisti

import (
	"regexp"
	"strconv"
	"strings"
)

// ScannedRoom holds parsed room output from Kallisti's ANSI room display.
type ScannedRoom struct {
	Vnum       string
	Name       string
	AreaName   string
	Terrain    string
	HasHeader  bool
	Flags      map[string]bool
	Exits      []string
	Mobs       []ScannedEntity
	Players    []ScannedEntity
	Items      []ScannedEntity
	Corpses    []ScannedEntity
	BloodTrail string
	HuntTracks string
}

// ScannedEntity represents a mob, player, item, or corpse parsed from a room description.
type ScannedEntity struct {
	Name        string
	Description string
	Quantity    int
	HasQuest    bool
	Fighting    bool
	Flags       []string
}

var (
	reRoomNoCompass = regexp.MustCompile(`^.* (\[ [ NSWEUD<>v^\|\(\)\[\]]* \] *)$`)
	reRoomCompass   = regexp.MustCompile(`^.* \|`)
	reRoomNoExits   = regexp.MustCompile(`^.* \[ No exits! \]`)
	reCompass0      = regexp.MustCompile(`^(.*)  +([0-9]+[ap]m)* \| (.*)`)
	reHeaderPlain   = regexp.MustCompile(`^([^\[]+)( \[ .* \])*( \[ .* \])`)
	reItemQty       = regexp.MustCompile(`\(([0-9]+)\)`)
	reMobQty        = regexp.MustCompile(`\[([0-9]+)\]`)
	reImmVnum       = regexp.MustCompile(`(?i)\s*Vnum:\s*\[\d+\]`)
	reQuestLine     = regexp.MustCompile(`\x1b\[0;37m\.\.\.\..*may have a \x1b\[22;36mquest\x1b\[0m for you`)
	rePlayerLine    = regexp.MustCompile(`^(?:\x1b\[[01](?:;[0-9]+)*m)+\x1b\[1;33m([A-Z]\w+)\x1b\[0m`)
	reMobLine       = regexp.MustCompile(`^(?:\x1b\[1;37m|\x1b\[0;37m\x1b\[1;3[0-9]m)+.*`)
	reItemLine      = regexp.MustCompile(`^\x1b\[0;37m.*`)
	reBloodTrail    = regexp.MustCompile(`^There is a trail of fresh blood here leading (.*)\.`)
	reHuntTracks    = regexp.MustCompile(`^\[\* You see your target's tracks leading (\w+)\.`)
	reHuntFound     = regexp.MustCompile(`^\[\* You found `)
	reNormalWhite   = regexp.MustCompile(`^\x1b\[22;37m`)
)

var headerFlagNames = []string{
	"RegenHp", "RegenMp", "RegenSp", "Wild Magic", "NoMagic", "SetRecall", "Warded", "Bank",
}

type rawLine struct {
	raw      string
	stripped string
}

// RoomWatcher buffers lines starting at a bold-magenta Kallisti room header and parses
// them into a ScannedRoom when the prompt arrives.
type RoomWatcher struct {
	capturing bool
	buf       []rawLine
	lastRoom  ScannedRoom
}

func (rw *RoomWatcher) OnLine(raw, stripped, areaName string) {
	// Detect bold-magenta room header.
	if strings.Contains(raw, "\x1b[1;35m") {
		isCompass := reRoomCompass.MatchString(stripped)
		isNoCompass := reRoomNoCompass.MatchString(stripped)
		isNoExits := reRoomNoExits.MatchString(stripped)
		isWild := areaName == "The Wilderness" && len(stripped) <= 40 && strings.Index(raw, "\x1b[1;35m") <= 5 && !strings.Contains(stripped, " - ")
		if isCompass || isNoCompass || isNoExits || isWild {
			rw.capturing = true
			rw.buf = rw.buf[:0]
		}
	}

	if rw.capturing {
		rw.buf = append(rw.buf, rawLine{raw: raw, stripped: stripped})
		if len(rw.buf) > 120 {
			rw.capturing = false
		}
	}
}

// OnPrompt finalizes any buffered room lines and returns (ScannedRoom, true) if a room was parsed.
func (rw *RoomWatcher) OnPrompt(vnum, name, areaName, terrain string) (ScannedRoom, bool) {
	if !rw.capturing || len(rw.buf) == 0 {
		return ScannedRoom{}, false
	}
	rw.capturing = false
	lines := rw.buf
	rw.buf = nil

	sr := ParseRoomLines(lines)
	sr.Vnum = vnum
	if name != "" {
		sr.Name = name
	}
	sr.AreaName = areaName
	if terrain != "" {
		sr.Terrain = terrain
	}
	rw.lastRoom = sr
	return sr, true
}

func (rw *RoomWatcher) LastRoom() ScannedRoom {
	return rw.lastRoom
}

// ParseRoomLines parses captured ANSI room lines into structured room entities and flags.
func ParseRoomLines(lines []rawLine) ScannedRoom {
	sr := ScannedRoom{
		Flags: make(map[string]bool),
	}
	if len(lines) == 0 {
		return sr
	}

	headerEnd := 1
	headerFlagsStr := ""
	exitsStr := ""

	if strings.Contains(lines[0].stripped, "|") && len(lines) >= 3 {
		headerEnd = 3
		sr.HasHeader = true
		if m := reCompass0.FindStringSubmatch(lines[0].stripped); m != nil {
			sr.Name = strings.TrimSpace(m[1])
			exitsStr += m[3]
		}
		headerFlagsStr = lines[2].stripped
		exitsStr += lines[1].stripped + lines[2].stripped
	} else {
		if m := reHeaderPlain.FindStringSubmatch(lines[0].stripped); m != nil {
			sr.HasHeader = true
			sr.Name = strings.TrimSpace(m[1])
			headerFlagsStr = m[2]
			exitsStr = m[3]
		} else {
			sr.Name = strings.TrimSpace(lines[0].stripped)
		}
	}

	for _, f := range headerFlagNames {
		if strings.Contains(headerFlagsStr, f) {
			sr.Flags[f] = true
		}
	}
	if !strings.Contains(strings.ToLower(exitsStr), "no exits") {
		for _, d := range []string{"N", "S", "E", "W", "U", "D"} {
			if strings.Contains(exitsStr, d) {
				sr.Exits = append(sr.Exits, d)
			}
		}
	}

	nextHasQuest := false
	for _, l := range lines[headerEnd:] {
		cleanRaw := reNormalWhite.ReplaceAllString(l.raw, "")
		s := strings.TrimSpace(l.stripped)
		if s == "" || strings.HasPrefix(s, "<") || strings.HasPrefix(s, ">") || strings.Contains(s, " tells you, '") {
			continue
		}

		if m := reBloodTrail.FindStringSubmatch(s); m != nil {
			sr.BloodTrail = m[1]
			continue
		}
		if m := reHuntTracks.FindStringSubmatch(s); m != nil {
			sr.HuntTracks = m[1]
			continue
		}
		if reHuntFound.MatchString(s) {
			sr.HuntTracks = "here"
			continue
		}
		if reQuestLine.MatchString(cleanRaw) {
			nextHasQuest = true
			continue
		}
		if m := rePlayerLine.FindStringSubmatch(cleanRaw); m != nil {
			sr.Players = append(sr.Players, ScannedEntity{
				Name:        m[1],
				Description: s,
				Quantity:    1,
				Fighting:    strings.Contains(s, "fighting"),
			})
			continue
		}
		if reMobLine.MatchString(cleanRaw) {
			cleanDesc := strings.TrimSpace(reImmVnum.ReplaceAllString(s, ""))
			qty := extractQty(cleanDesc, reMobQty)
			sr.Mobs = append(sr.Mobs, ScannedEntity{
				Description: cleanDesc,
				Quantity:    qty,
				HasQuest:    nextHasQuest,
				Fighting:    strings.Contains(cleanDesc, "fighting"),
			})
			nextHasQuest = false
			continue
		}
		if reItemLine.MatchString(cleanRaw) {
			cleanDesc := strings.TrimSpace(reImmVnum.ReplaceAllString(s, ""))
			qty := extractQty(cleanDesc, reItemQty)
			if (strings.Contains(cleanDesc, "corpse") && strings.Contains(cleanDesc, "lying")) || strings.Contains(cleanDesc, "pile of ashes lie here") {
				sr.Corpses = append(sr.Corpses, ScannedEntity{
					Description: cleanDesc,
					Quantity:    qty,
				})
			} else {
				sr.Items = append(sr.Items, ScannedEntity{
					Description: cleanDesc,
					Quantity:    qty,
				})
			}
		}
	}

	return sr
}

func extractQty(s string, re *regexp.Regexp) int {
	if m := re.FindStringSubmatch(s); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	return 1
}
