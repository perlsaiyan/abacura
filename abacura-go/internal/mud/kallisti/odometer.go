package kallisti

import (
	"fmt"
	"sync"
	"time"
)

// MissionMetrics tracks XP, gold, kills, and elapsed time for one mission/area segment.
type MissionMetrics struct {
	Mission   string
	StartTime time.Time
	StopTime  time.Time
	StartXP   int64
	EndXP     int64
	StartGold int64
	EndGold   int64
	Kills     int
	RareKills int
}

func (m MissionMetrics) Elapsed() time.Duration {
	if m.StartTime.IsZero() {
		return 0
	}
	end := m.StopTime
	if end.IsZero() {
		end = time.Now()
	}
	if d := end.Sub(m.StartTime); d > 0 {
		return d
	}
	return time.Second
}

func (m MissionMetrics) EarnedXP() int64 {
	if m.EndXP >= m.StartXP {
		return m.EndXP - m.StartXP
	}
	return 0
}

func (m MissionMetrics) EarnedGold() int64 {
	return m.EndGold - m.StartGold
}

func (m MissionMetrics) XPPerHour() float64 {
	hrs := m.Elapsed().Hours()
	if hrs <= 0 {
		return 0
	}
	return float64(m.EarnedXP()) / hrs
}

func (m MissionMetrics) GoldPerHour() float64 {
	hrs := m.Elapsed().Hours()
	if hrs <= 0 {
		return 0
	}
	return float64(m.EarnedGold()) / hrs
}

func (m MissionMetrics) KillsPerHour() float64 {
	hrs := m.Elapsed().Hours()
	if hrs <= 0 {
		return 0
	}
	return float64(m.Kills) / hrs
}

// Odometer maintains the current mission plus historical missions.
type Odometer struct {
	mu      sync.RWMutex
	history []MissionMetrics
}

func NewOdometer() *Odometer {
	return &Odometer{}
}

// ActiveMission returns the name of the currently active odometer segment, if any.
func (o *Odometer) ActiveMission() string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if len(o.history) == 0 {
		return ""
	}
	last := o.history[len(o.history)-1]
	if !last.StopTime.IsZero() {
		return ""
	}
	return last.Mission
}

// Start closes any active mission and begins a new one.
func (o *Odometer) Start(mission string, xp, totalGold int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	if len(o.history) > 0 && o.history[len(o.history)-1].StopTime.IsZero() {
		o.history[len(o.history)-1].EndXP = xp
		o.history[len(o.history)-1].EndGold = totalGold
		o.history[len(o.history)-1].StopTime = now
	}
	if mission == "" {
		mission = "session"
	}
	o.history = append(o.history, MissionMetrics{
		Mission:   mission,
		StartTime: now,
		StartXP:   xp,
		EndXP:     xp,
		StartGold: totalGold,
		EndGold:   totalGold,
	})
	if len(o.history) > 50 {
		o.history = o.history[len(o.history)-50:]
	}
}

// Update refreshes live XP & gold totals on the active mission.
func (o *Odometer) Update(xp, totalGold int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.history) == 0 {
		o.history = append(o.history, MissionMetrics{
			Mission:   "session",
			StartTime: time.Now(),
			StartXP:   xp,
			EndXP:     xp,
			StartGold: totalGold,
			EndGold:   totalGold,
		})
		return
	}
	cur := &o.history[len(o.history)-1]
	if cur.StartXP == 0 && xp > 0 {
		cur.StartXP = xp
	}
	if cur.StartGold == 0 && totalGold > 0 {
		cur.StartGold = totalGold
	}
	cur.EndXP = xp
	cur.EndGold = totalGold
}

// RecordKill increments kill counts on the active mission.
func (o *Odometer) RecordKill(rare bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.history) == 0 {
		return
	}
	cur := &o.history[len(o.history)-1]
	cur.Kills++
	if rare {
		cur.RareKills++
	}
}

// Reset clears history and starts a fresh mission.
func (o *Odometer) Reset(mission string, xp, totalGold int64) {
	o.mu.Lock()
	o.history = nil
	o.mu.Unlock()
	o.Start(mission, xp, totalGold)
}

// Recent returns the last n missions (newest first).
func (o *Odometer) Recent(n int) []MissionMetrics {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if len(o.history) == 0 {
		return nil
	}
	if n <= 0 || n > len(o.history) {
		n = len(o.history)
	}
	out := make([]MissionMetrics, 0, n)
	for i := len(o.history) - 1; i >= len(o.history)-n; i-- {
		out = append(out, o.history[i])
	}
	return out
}

// HumanFormat formats large numbers cleanly (e.g., 1.2M, 45.3K).
func HumanFormat(v float64) string {
	abs := v
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case abs >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case abs >= 1e3:
		return fmt.Sprintf("%.1fK", v/1e3)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}
