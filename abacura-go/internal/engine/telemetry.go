package engine

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
)

// AreaStatSnapshot summarizes live or persisted telemetry for one zone.
type AreaStatSnapshot struct {
	Character   string  `json:"character"`
	Area        string  `json:"area"`
	DurationSec float64 `json:"duration_sec"`
	XPGained    int64   `json:"xp_gained"`
	XPPerHr     float64 `json:"xp_per_hr"`
	GoldGained  int64   `json:"gold_gained"`
	GoldPerHr   float64 `json:"gold_per_hr"`
	Kills       int64   `json:"kills"`
	KillsPerHr  float64 `json:"kills_per_hr"`
	Deaths      int64   `json:"deaths"`
}

type areaAccum struct {
	durationSec float64
	xp          int64
	gold        int64
	kills       int64
	deaths      int64
}

// ZoneTelemetryTracker automatically tracks per-character, per-area XP/hr, Gold/hr,
// kills/hr, and deaths across zone transitions and persists deltas to SQLite.
type ZoneTelemetryTracker struct {
	mu    sync.Mutex
	store *storage.Store

	// Active segment (unflushed delta for current char + area).
	curChar     string
	curArea     string
	lastTickAt  time.Time
	lastFlushAt time.Time
	hasBaseline bool
	lastXP      int64
	lastGold    int64
	seg         areaAccum

	// Live in-memory session totals keyed by "char|area" (resettable with `#stats reset`).
	startedAt time.Time
	live      map[string]*areaAccum
	liveMeta  map[string][2]string // key -> {char, area}
}

func NewZoneTelemetryTracker(store *storage.Store) *ZoneTelemetryTracker {
	now := time.Now()
	return &ZoneTelemetryTracker{
		store:     store,
		startedAt: now,
		live:      make(map[string]*areaAccum),
		liveMeta:  make(map[string][2]string),
	}
}

func telemetryKey(ch, area string) string {
	return strings.ToLower(ch) + "|" + strings.ToLower(area)
}

func (t *ZoneTelemetryTracker) liveBucketLocked(ch, area string) *areaAccum {
	k := telemetryKey(ch, area)
	if a, ok := t.live[k]; ok {
		return a
	}
	a := &areaAccum{}
	t.live[k] = a
	t.liveMeta[k] = [2]string{ch, area}
	return a
}

// OnVitals updates active duration, XP, and Gold telemetry from incoming GMCP/MSDP vitals.
func (t *ZoneTelemetryTracker) OnVitals(v mud.GenericVitals, now time.Time) {
	if t == nil {
		return
	}
	ch := strings.TrimSpace(v.Name)
	area := strings.TrimSpace(v.AreaName)
	if ch == "" || area == "" {
		return
	}

	var toFlush *storage.ZoneTelemetryDelta

	t.mu.Lock()
	if t.curChar == "" {
		t.curChar = ch
		t.curArea = area
		t.lastTickAt = now
		t.lastFlushAt = now
		t.lastXP = v.XP
		t.lastGold = v.Gold
		t.hasBaseline = true
		t.liveBucketLocked(ch, area)
		t.mu.Unlock()
		return
	}

	// Accumulate elapsed wall time cleanly (cap single step at 60s to ignore sleep/suspend gaps).
	if !t.lastTickAt.IsZero() && now.After(t.lastTickAt) {
		dt := now.Sub(t.lastTickAt).Seconds()
		if dt > 0 && dt <= 60 {
			t.seg.durationSec += dt
			t.liveBucketLocked(t.curChar, t.curArea).durationSec += dt
		}
	}
	t.lastTickAt = now

	// Character switch: flush previous character cleanly and reset XP/Gold baselines!
	if !strings.EqualFold(ch, t.curChar) {
		toFlush = t.takeFlushDeltaLocked(now)
		t.curChar = ch
		t.curArea = area
		t.lastXP = v.XP
		t.lastGold = v.Gold
		t.hasBaseline = true
		t.liveBucketLocked(ch, area)
		t.mu.Unlock()
		t.persistDelta(toFlush)
		return
	}

	// Same character: compute positive XP and earned Gold deltas (skip bank rooms & huge withdrawals).
	if t.hasBaseline {
		if v.XP > t.lastXP {
			dxp := v.XP - t.lastXP
			// Ignore bogus jumps if initial XP was 0 before first Char.Experience packet.
			if t.lastXP > 0 {
				t.seg.xp += dxp
				t.liveBucketLocked(t.curChar, t.curArea).xp += dxp
			}
		}
		isBank := strings.Contains(strings.ToLower(v.RoomName), "bank")
		if !isBank && v.Gold > t.lastGold && t.lastGold > 0 {
			dg := v.Gold - t.lastGold
			if dg < 500000 {
				t.seg.gold += dg
				t.liveBucketLocked(t.curChar, t.curArea).gold += dg
			}
		}
	}
	if v.XP > 0 {
		t.lastXP = v.XP
	}
	if v.Gold > 0 {
		t.lastGold = v.Gold
	}
	t.hasBaseline = true

	// Area change: flush old area delta and begin tracking the new area.
	if !strings.EqualFold(area, t.curArea) {
		toFlush = t.takeFlushDeltaLocked(now)
		t.curArea = area
		t.liveBucketLocked(ch, area)
	} else if now.Sub(t.lastFlushAt) >= 30*time.Second {
		toFlush = t.takeFlushDeltaLocked(now)
	}
	t.mu.Unlock()

	t.persistDelta(toFlush)
}

// OnLine tracks kills and deaths from incoming stripped MUD text.
func (t *ZoneTelemetryTracker) OnLine(stripped string, now time.Time) {
	if t == nil || stripped == "" {
		return
	}
	isDeath := strings.Contains(stripped, "You are dead!") || strings.Contains(stripped, "You have been KILLED")
	isKill := !isDeath && strings.Contains(stripped, " is dead!") && strings.Contains(stripped, "R.I.P.")
	if !isKill && !isDeath {
		return
	}

	t.mu.Lock()
	if t.curChar != "" && t.curArea != "" {
		b := t.liveBucketLocked(t.curChar, t.curArea)
		if isKill {
			t.seg.kills++
			b.kills++
		}
		if isDeath {
			t.seg.deaths++
			b.deaths++
		}
	}
	t.mu.Unlock()
}

// Flush persists any buffered telemetry delta to SQLite (called on Disconnect/Close/Query).
func (t *ZoneTelemetryTracker) Flush(now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.curChar != "" && !t.lastTickAt.IsZero() && now.After(t.lastTickAt) {
		dt := now.Sub(t.lastTickAt).Seconds()
		if dt > 0 && dt <= 60 {
			t.seg.durationSec += dt
			t.liveBucketLocked(t.curChar, t.curArea).durationSec += dt
		}
		t.lastTickAt = now
	}
	delta := t.takeFlushDeltaLocked(now)
	t.mu.Unlock()

	t.persistDelta(delta)
}

// ResetLive clears in-memory live session counters (preserving historical SQLite benchmarks).
func (t *ZoneTelemetryTracker) ResetLive() {
	if t == nil {
		return
	}
	t.Flush(time.Now())
	t.mu.Lock()
	t.startedAt = time.Now()
	t.live = make(map[string]*areaAccum)
	t.liveMeta = make(map[string][2]string)
	if t.curChar != "" && t.curArea != "" {
		t.liveBucketLocked(t.curChar, t.curArea)
	}
	t.mu.Unlock()
}

func (t *ZoneTelemetryTracker) takeFlushDeltaLocked(now time.Time) *storage.ZoneTelemetryDelta {
	if t.curChar == "" || t.curArea == "" {
		return nil
	}
	if t.seg.durationSec < 0.5 && t.seg.xp == 0 && t.seg.gold == 0 && t.seg.kills == 0 && t.seg.deaths == 0 {
		return nil
	}
	d := &storage.ZoneTelemetryDelta{
		Character:   t.curChar,
		Area:        t.curArea,
		Day:         now.Format("2006-01-02"),
		DurationSec: t.seg.durationSec,
		XPGained:    t.seg.xp,
		GoldGained:  t.seg.gold,
		Kills:       t.seg.kills,
		Deaths:      t.seg.deaths,
	}
	t.seg = areaAccum{}
	t.lastFlushAt = now
	return d
}

func (t *ZoneTelemetryTracker) persistDelta(d *storage.ZoneTelemetryDelta) {
	if d == nil || t.store == nil {
		return
	}
	_ = t.store.RecordZoneTelemetry(*d)
}

// LiveSnapshot returns per-zone live session statistics sorted by XP gained descending.
func (t *ZoneTelemetryTracker) LiveSnapshot() []AreaStatSnapshot {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	var extraDT float64
	if t.curChar != "" && !t.lastTickAt.IsZero() && now.After(t.lastTickAt) {
		dt := now.Sub(t.lastTickAt).Seconds()
		if dt > 0 && dt <= 60 {
			extraDT = dt
		}
	}
	curKey := ""
	if t.curChar != "" && t.curArea != "" {
		curKey = telemetryKey(t.curChar, t.curArea)
	}

	out := make([]AreaStatSnapshot, 0, len(t.live))
	for k, a := range t.live {
		meta := t.liveMeta[k]
		dur := a.durationSec
		if k == curKey {
			dur += extraDT
		}
		out = append(out, buildAreaStat(meta[0], meta[1], dur, a.xp, a.gold, a.kills, a.deaths))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].XPGained != out[j].XPGained {
			return out[i].XPGained > out[j].XPGained
		}
		return out[i].DurationSec > out[j].DurationSec
	})
	return out
}

func buildAreaStat(ch, area string, durSec float64, xp, gold, kills, deaths int64) AreaStatSnapshot {
	hrs := durSec / 3600.0
	var xph, gph, kph float64
	if hrs >= 1.0/3600.0 {
		xph = float64(xp) / hrs
		gph = float64(gold) / hrs
		kph = float64(kills) / hrs
	}
	return AreaStatSnapshot{
		Character:   ch,
		Area:        area,
		DurationSec: durSec,
		XPGained:    xp,
		XPPerHr:     xph,
		GoldGained:  gold,
		GoldPerHr:   gph,
		Kills:       kills,
		KillsPerHr:  kph,
		Deaths:      deaths,
	}
}

// FormatReport renders a clean `#stats` / `#bench` cross-zone benchmark table.
func (t *ZoneTelemetryTracker) FormatReport(args string) string {
	arg := strings.TrimSpace(args)
	low := strings.ToLower(arg)

	if low == "reset" {
		t.ResetLive()
		return "# [stats] Live session zone telemetry reset (SQLite history preserved)."
	}

	t.Flush(time.Now())

	var rows []AreaStatSnapshot
	header := ""

	if low == "" || low == "live" || low == "session" {
		rows = t.LiveSnapshot()
		t.mu.Lock()
		win := time.Since(t.startedAt).Round(time.Second)
		t.mu.Unlock()
		header = fmt.Sprintf("# [stats] Live Session Zone Benchmarks (window %s):", win)
	} else if t.store != nil {
		charFilter := ""
		daysBack := 0
		label := "All-Time"
		switch low {
		case "all", "history":
			// all chars, all time
		case "today":
			daysBack = 1
			label = "Today"
		default:
			charFilter = arg
			label = "All-Time (" + arg + ")"
		}
		dbRows, err := t.store.QueryZoneTelemetry(charFilter, daysBack)
		if err != nil {
			return fmt.Sprintf("# [stats] Query error: %v", err)
		}
		for _, r := range dbRows {
			rows = append(rows, buildAreaStat(r.Character, r.Area, r.DurationSec, r.XPGained, r.GoldGained, r.Kills, r.Deaths))
		}
		header = fmt.Sprintf("# [stats] Persisted %s Zone Benchmarks:", label)
	} else {
		rows = t.LiveSnapshot()
		header = "# [stats] Live Zone Benchmarks (SQLite disabled):"
	}

	var b strings.Builder
	b.WriteString(header + "\n")
	if len(rows) == 0 {
		b.WriteString("  (no zone activity recorded yet — kill mobs or move areas)\n")
		b.WriteString("  Tip: `#stats [live|today|all|<char>|reset]`")
		return b.String()
	}

	b.WriteString(fmt.Sprintf("  %-10s %-22s %7s %10s %10s %9s %6s\n",
		"Char", "Area", "Time", "XP", "XP/hr", "Gold/hr", "Kills"))
	for i, r := range rows {
		if i >= 15 {
			b.WriteString(fmt.Sprintf("  ... +%d more\n", len(rows)-15))
			break
		}
		b.WriteString(fmt.Sprintf("  %-10s %-22s %7s %10s %10s %9s %6d\n",
			trimStatStr(r.Character, 10),
			trimStatStr(r.Area, 22),
			formatStatDur(r.DurationSec),
			formatStatNum(float64(r.XPGained)),
			formatStatNum(r.XPPerHr),
			formatStatNum(r.GoldPerHr),
			r.Kills,
		))
	}
	b.WriteString("  Tip: `#stats [live|today|all|<char>|reset]`")
	return b.String()
}

func trimStatStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}

func formatStatDur(secs float64) string {
	s := int(secs)
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	if m < 60 {
		return fmt.Sprintf("%dm%02ds", m, s%60)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

func formatStatNum(v float64) string {
	switch {
	case v >= 1e9:
		return fmt.Sprintf("%.2fB", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.1fk", v/1e3)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}
