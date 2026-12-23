package perf

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultRingCap = 256

// HistSummary is a JSON-friendly percentile summary for a duration histogram.
type HistSummary struct {
	Count uint64  `json:"count"`
	AvgMs float64 `json:"avg_ms"`
	P50Ms float64 `json:"p50_ms"`
	P95Ms float64 `json:"p95_ms"`
	MaxMs float64 `json:"max_ms"`
	LastMs float64 `json:"last_ms"`
}

// Histogram records recent durations in a fixed-capacity ring buffer alongside lifetime stats.
type Histogram struct {
	mu      sync.Mutex
	ring    []time.Duration
	idx     int
	filled  bool
	count   uint64
	total   time.Duration
	maxDur  time.Duration
	lastDur time.Duration
}

// NewHistogram creates a histogram retaining the latest cap samples (default 256).
func NewHistogram(cap int) *Histogram {
	if cap <= 0 {
		cap = defaultRingCap
	}
	return &Histogram{ring: make([]time.Duration, cap)}
}

// Record adds a duration sample.
func (h *Histogram) Record(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.mu.Lock()
	if len(h.ring) == 0 {
		h.ring = make([]time.Duration, defaultRingCap)
	}
	h.ring[h.idx] = d
	h.idx++
	if h.idx >= len(h.ring) {
		h.idx = 0
		h.filled = true
	}
	h.count++
	h.total += d
	h.lastDur = d
	if d > h.maxDur {
		h.maxDur = d
	}
	h.mu.Unlock()
}

// Reset clears all samples and counters.
func (h *Histogram) Reset() {
	h.mu.Lock()
	h.idx = 0
	h.filled = false
	h.count = 0
	h.total = 0
	h.maxDur = 0
	h.lastDur = 0
	h.mu.Unlock()
}

// Summary computes Count, Avg, P50, P95, Max, and Last in milliseconds.
func (h *Histogram) Summary() HistSummary {
	h.mu.Lock()
	n := h.idx
	if h.filled {
		n = len(h.ring)
	}
	if h.count == 0 || n == 0 {
		h.mu.Unlock()
		return HistSummary{}
	}
	samples := make([]time.Duration, n)
	copy(samples, h.ring[:n])
	cnt := h.count
	total := h.total
	maxD := h.maxDur
	lastD := h.lastDur
	h.mu.Unlock()

	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	pct := func(p float64) time.Duration {
		if len(samples) == 0 {
			return 0
		}
		pos := int(math.Ceil(p*float64(len(samples)))) - 1
		if pos < 0 {
			pos = 0
		}
		if pos >= len(samples) {
			pos = len(samples) - 1
		}
		return samples[pos]
	}

	return HistSummary{
		Count:  cnt,
		AvgMs:  toMs(total) / float64(cnt),
		P50Ms:  toMs(pct(0.50)),
		P95Ms:  toMs(pct(0.95)),
		MaxMs:  toMs(maxD),
		LastMs: toMs(lastD),
	}
}

func toMs(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// NamedStat summarizes execution time for a named trigger, ticker, or event handler.
type NamedStat struct {
	Name    string  `json:"name"`
	Count   uint64  `json:"count"`
	TotalMs float64 `json:"total_ms"`
	AvgMs   float64 `json:"avg_ms"`
	MaxMs   float64 `json:"max_ms"`
}

type namedAgg struct {
	count uint64
	total time.Duration
	max   time.Duration
}

type pendingCmd struct {
	sentAt   time.Time
	mudQueue int
}

// SessionMetrics holds latency, queue, and Lua runtime telemetry for a single session.
type SessionMetrics struct {
	Name string

	IdleRTT     *Histogram
	QueuedRTT   *Histogram
	LuaLockWait *Histogram
	LuaExec     *Histogram

	mu              sync.Mutex
	startedAt       time.Time
	pending         []pendingCmd
	lastMudQueue    int
	maxMudQueue     int
	commandsSent    uint64
	linesReceived   uint64
	promptsReceived uint64
	queueWait       map[string]*Histogram
	queueDispatched map[string]uint64
	queueFlushed    map[string]uint64
	queueExpired    uint64
	luaTriggers     map[string]*namedAgg
	luaTickers      map[string]*namedAgg
	luaEvents       map[string]*namedAgg
}

func newSessionMetrics(name string) *SessionMetrics {
	return &SessionMetrics{
		Name:            name,
		IdleRTT:         NewHistogram(defaultRingCap),
		QueuedRTT:       NewHistogram(defaultRingCap),
		LuaLockWait:     NewHistogram(defaultRingCap),
		LuaExec:         NewHistogram(defaultRingCap),
		startedAt:       time.Now(),
		queueWait:       make(map[string]*Histogram),
		queueDispatched: make(map[string]uint64),
		queueFlushed:    make(map[string]uint64),
		luaTriggers:     make(map[string]*namedAgg),
		luaTickers:      make(map[string]*namedAgg),
		luaEvents:       make(map[string]*namedAgg),
	}
}

// RecordCommandSent notes an outgoing MUD command so the next response/prompt records RTT.
func (s *SessionMetrics) RecordCommandSent(mudQueueDepth int, now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.commandsSent++
	s.lastMudQueue = mudQueueDepth
	if mudQueueDepth > s.maxMudQueue {
		s.maxMudQueue = mudQueueDepth
	}
	// Keep pending queue bounded so disconnected/silent bursts never grow unbounded.
	if len(s.pending) >= 32 {
		s.pending = s.pending[1:]
	}
	s.pending = append(s.pending, pendingCmd{sentAt: now, mudQueue: mudQueueDepth})
	s.mu.Unlock()
}

// RecordMudQueue updates the live/peak server-side command queue depth reported via GMCP/MSDP.
func (s *SessionMetrics) RecordMudQueue(depth int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.lastMudQueue = depth
	if depth > s.maxMudQueue {
		s.maxMudQueue = depth
	}
	s.mu.Unlock()
}

// RecordIncoming records an incoming MUD line or prompt and completes the oldest pending RTT sample.
func (s *SessionMetrics) RecordIncoming(isPrompt bool, now time.Time) {
	if s == nil {
		return
	}
	var sample *pendingCmd
	s.mu.Lock()
	if isPrompt {
		s.promptsReceived++
	} else {
		s.linesReceived++
	}
	// Drop stale samples (>30s old, e.g. dropped packet or silent login command)
	for len(s.pending) > 0 && now.Sub(s.pending[0].sentAt) > 30*time.Second {
		s.pending = s.pending[1:]
	}
	if len(s.pending) > 0 {
		p := s.pending[0]
		s.pending = s.pending[1:]
		sample = &p
	}
	s.mu.Unlock()

	if sample != nil {
		rtt := now.Sub(sample.sentAt)
		if sample.mudQueue > 0 {
			s.QueuedRTT.Record(rtt)
		} else {
			s.IdleRTT.Record(rtt)
		}
	}
}

// RecordQueueDispatch records enqueue->dispatch latency for a task queue item.
func (s *SessionMetrics) RecordQueueDispatch(queueName string, wait time.Duration) {
	if s == nil {
		return
	}
	q := strings.ToLower(strings.TrimSpace(queueName))
	if q == "" {
		q = "any"
	}
	s.mu.Lock()
	h, ok := s.queueWait[q]
	if !ok {
		h = NewHistogram(128)
		s.queueWait[q] = h
	}
	s.queueDispatched[q]++
	s.mu.Unlock()
	h.Record(wait)
}

// RecordQueueFlush records tasks dropped by a queue flush.
func (s *SessionMetrics) RecordQueueFlush(queueName string, dropped int) {
	if s == nil || dropped <= 0 {
		return
	}
	q := strings.ToLower(strings.TrimSpace(queueName))
	if q == "" {
		q = "all"
	}
	s.mu.Lock()
	s.queueFlushed[q] += uint64(dropped)
	s.mu.Unlock()
}

// RecordQueueExpire records tasks dropped due to timeout.
func (s *SessionMetrics) RecordQueueExpire(dropped int) {
	if s == nil || dropped <= 0 {
		return
	}
	s.mu.Lock()
	s.queueExpired += uint64(dropped)
	s.mu.Unlock()
}

// RecordLuaLockWait records time spent waiting to acquire the Lua VM mutex.
func (s *SessionMetrics) RecordLuaLockWait(d time.Duration) {
	if s == nil {
		return
	}
	s.LuaLockWait.Record(d)
}

// RecordLuaTrigger records execution duration for a named Lua trigger.
func (s *SessionMetrics) RecordLuaTrigger(name string, d time.Duration) {
	if s == nil {
		return
	}
	s.LuaExec.Record(d)
	s.mu.Lock()
	recordNamed(s.luaTriggers, name, d)
	s.mu.Unlock()
}

// RecordLuaTicker records execution duration for a named Lua ticker.
func (s *SessionMetrics) RecordLuaTicker(name string, d time.Duration) {
	if s == nil {
		return
	}
	s.LuaExec.Record(d)
	s.mu.Lock()
	recordNamed(s.luaTickers, name, d)
	s.mu.Unlock()
}

// RecordLuaEvent records execution duration for a named Lua event handler.
func (s *SessionMetrics) RecordLuaEvent(name string, d time.Duration) {
	if s == nil {
		return
	}
	s.LuaExec.Record(d)
	s.mu.Lock()
	recordNamed(s.luaEvents, name, d)
	s.mu.Unlock()
}

func recordNamed(m map[string]*namedAgg, name string, d time.Duration) {
	if name == "" {
		name = "(unnamed)"
	}
	agg, ok := m[name]
	if !ok {
		agg = &namedAgg{}
		m[name] = agg
	}
	agg.count++
	agg.total += d
	if d > agg.max {
		agg.max = d
	}
}

func topNamed(m map[string]*namedAgg, limit int) []NamedStat {
	out := make([]NamedStat, 0, len(m))
	for name, agg := range m {
		if agg.count == 0 {
			continue
		}
		out = append(out, NamedStat{
			Name:    name,
			Count:   agg.count,
			TotalMs: toMs(agg.total),
			AvgMs:   toMs(agg.total) / float64(agg.count),
			MaxMs:   toMs(agg.max),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalMs != out[j].TotalMs {
			return out[i].TotalMs > out[j].TotalMs
		}
		return out[i].MaxMs > out[j].MaxMs
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Reset clears all metrics for this session.
func (s *SessionMetrics) Reset() {
	if s == nil {
		return
	}
	s.IdleRTT.Reset()
	s.QueuedRTT.Reset()
	s.LuaLockWait.Reset()
	s.LuaExec.Reset()
	s.mu.Lock()
	s.startedAt = time.Now()
	s.pending = nil
	s.maxMudQueue = s.lastMudQueue
	s.commandsSent = 0
	s.linesReceived = 0
	s.promptsReceived = 0
	s.queueWait = make(map[string]*Histogram)
	s.queueDispatched = make(map[string]uint64)
	s.queueFlushed = make(map[string]uint64)
	s.queueExpired = 0
	s.luaTriggers = make(map[string]*namedAgg)
	s.luaTickers = make(map[string]*namedAgg)
	s.luaEvents = make(map[string]*namedAgg)
	s.mu.Unlock()
}

// QueueStat summarizes wait time and throughput for a single client task queue.
type QueueStat struct {
	Queue      string      `json:"queue"`
	Dispatched uint64      `json:"dispatched"`
	Flushed    uint64      `json:"flushed"`
	Wait       HistSummary `json:"wait"`
}

// SessionSnapshot is a serializable point-in-time snapshot of SessionMetrics.
type SessionSnapshot struct {
	Session         string      `json:"session"`
	UptimeSec       float64     `json:"uptime_sec"`
	CommandsSent    uint64      `json:"commands_sent"`
	LinesReceived   uint64      `json:"lines_received"`
	PromptsReceived uint64      `json:"prompts_received"`
	LastMudQueue    int         `json:"last_mud_queue"`
	MaxMudQueue     int         `json:"max_mud_queue"`
	IdleRTT         HistSummary `json:"idle_rtt"`
	QueuedRTT       HistSummary `json:"queued_rtt"`
	Queues          []QueueStat `json:"queues"`
	QueueExpired    uint64      `json:"queue_expired"`
	LuaLockWait     HistSummary `json:"lua_lock_wait"`
	LuaExec         HistSummary `json:"lua_exec"`
	TopTriggers     []NamedStat `json:"top_triggers"`
	TopTickers      []NamedStat `json:"top_tickers"`
	TopEvents       []NamedStat `json:"top_events"`
}

// Snapshot returns a thread-safe snapshot of all session metrics.
func (s *SessionMetrics) Snapshot() SessionSnapshot {
	if s == nil {
		return SessionSnapshot{}
	}
	s.mu.Lock()
	snap := SessionSnapshot{
		Session:         s.Name,
		UptimeSec:       time.Since(s.startedAt).Seconds(),
		CommandsSent:    s.commandsSent,
		LinesReceived:   s.linesReceived,
		PromptsReceived: s.promptsReceived,
		LastMudQueue:    s.lastMudQueue,
		MaxMudQueue:     s.maxMudQueue,
		IdleRTT:         s.IdleRTT.Summary(),
		QueuedRTT:       s.QueuedRTT.Summary(),
		QueueExpired:    s.queueExpired,
		LuaLockWait:     s.LuaLockWait.Summary(),
		LuaExec:         s.LuaExec.Summary(),
		TopTriggers:     topNamed(s.luaTriggers, 8),
		TopTickers:      topNamed(s.luaTickers, 8),
		TopEvents:       topNamed(s.luaEvents, 6),
	}
	qNames := make(map[string]struct{})
	for q := range s.queueWait {
		qNames[q] = struct{}{}
	}
	for q := range s.queueDispatched {
		qNames[q] = struct{}{}
	}
	for q := range s.queueFlushed {
		qNames[q] = struct{}{}
	}
	qHists := make(map[string]*Histogram, len(s.queueWait))
	for q, h := range s.queueWait {
		qHists[q] = h
	}
	qDisp := make(map[string]uint64, len(s.queueDispatched))
	for q, n := range s.queueDispatched {
		qDisp[q] = n
	}
	qFlush := make(map[string]uint64, len(s.queueFlushed))
	for q, n := range s.queueFlushed {
		qFlush[q] = n
	}
	s.mu.Unlock()

	names := make([]string, 0, len(qNames))
	for q := range qNames {
		names = append(names, q)
	}
	sort.Strings(names)
	for _, q := range names {
		var ws HistSummary
		if h, ok := qHists[q]; ok {
			ws = h.Summary()
		}
		snap.Queues = append(snap.Queues, QueueStat{
			Queue:      q,
			Dispatched: qDisp[q],
			Flushed:    qFlush[q],
			Wait:       ws,
		})
	}
	return snap
}

// TUIMetrics tracks frontend rendering and map generation performance.
type TUIMetrics struct {
	ViewRender    *Histogram
	MapTileRender *Histogram
	MapTextRender *Histogram
}

// TUISnapshot is a serializable snapshot of TUI rendering timings.
type TUISnapshot struct {
	ViewRender    HistSummary `json:"view_render"`
	MapTileRender HistSummary `json:"map_tile_render"`
	MapTextRender HistSummary `json:"map_text_render"`
}

func newTUIMetrics() *TUIMetrics {
	return &TUIMetrics{
		ViewRender:    NewHistogram(defaultRingCap),
		MapTileRender: NewHistogram(128),
		MapTextRender: NewHistogram(128),
	}
}

func (t *TUIMetrics) RecordViewRender(d time.Duration) {
	if t != nil {
		t.ViewRender.Record(d)
	}
}

func (t *TUIMetrics) RecordMapTileRender(d time.Duration) {
	if t != nil {
		t.MapTileRender.Record(d)
	}
}

func (t *TUIMetrics) RecordMapTextRender(d time.Duration) {
	if t != nil {
		t.MapTextRender.Record(d)
	}
}

func (t *TUIMetrics) Reset() {
	if t == nil {
		return
	}
	t.ViewRender.Reset()
	t.MapTileRender.Reset()
	t.MapTextRender.Reset()
}

func (t *TUIMetrics) Snapshot() TUISnapshot {
	if t == nil {
		return TUISnapshot{}
	}
	return TUISnapshot{
		ViewRender:    t.ViewRender.Summary(),
		MapTileRender: t.MapTileRender.Summary(),
		MapTextRender: t.MapTextRender.Summary(),
	}
}

// PerfSnapshot bundles session metrics and global TUI render metrics.
type PerfSnapshot struct {
	Session SessionSnapshot `json:"session"`
	TUI     TUISnapshot     `json:"tui"`
}

// Collector manages per-session and TUI performance metrics across the client.
type Collector struct {
	mu          sync.RWMutex
	sessions    map[string]*SessionMetrics
	tui         *TUIMetrics
	remoteTUI   *TUISnapshot
	tuiResetGen atomic.Uint64
}

// NewCollector creates a new performance metrics collector.
func NewCollector() *Collector {
	return &Collector{
		sessions: make(map[string]*SessionMetrics),
		tui:      newTUIMetrics(),
	}
}

// Session returns (creating if needed) the SessionMetrics for sessionName.
func (c *Collector) Session(sessionName string) *SessionMetrics {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	sm, ok := c.sessions[sessionName]
	c.mu.RUnlock()
	if ok {
		return sm
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sm, ok = c.sessions[sessionName]; ok {
		return sm
	}
	sm = newSessionMetrics(sessionName)
	c.sessions[sessionName] = sm
	return sm
}

// TUI returns the TUI rendering metrics tracker.
func (c *Collector) TUI() *TUIMetrics {
	if c == nil {
		return nil
	}
	return c.tui
}

// SetRemoteTUI stores the latest TUI metrics snapshot pushed by an attached remote client
// so headless daemon `get_perf` / `#perf` reports live frontend render timings.
func (c *Collector) SetRemoteTUI(snap TUISnapshot) {
	if c == nil {
		return
	}
	cp := snap
	c.mu.Lock()
	c.remoteTUI = &cp
	c.mu.Unlock()
}

// TUIResetGen returns the monotonic reset generation counter for TUI metrics.
func (c *Collector) TUIResetGen() uint64 {
	if c == nil {
		return 0
	}
	return c.tuiResetGen.Load()
}

// Snapshot returns a combined PerfSnapshot for the named session and TUI.
func (c *Collector) Snapshot(sessionName string) PerfSnapshot {
	if c == nil {
		return PerfSnapshot{}
	}
	tuiSnap := c.tui.Snapshot()
	if tuiSnap.ViewRender.Count == 0 && tuiSnap.MapTileRender.Count == 0 && tuiSnap.MapTextRender.Count == 0 {
		c.mu.RLock()
		if c.remoteTUI != nil {
			tuiSnap = *c.remoteTUI
		}
		c.mu.RUnlock()
	}
	return PerfSnapshot{
		Session: c.Session(sessionName).Snapshot(),
		TUI:     tuiSnap,
	}
}

// Reset resets metrics for sessionName (and TUI metrics).
func (c *Collector) Reset(sessionName string) {
	if c == nil {
		return
	}
	if sessionName != "" {
		c.Session(sessionName).Reset()
	}
	c.tui.Reset()
	c.mu.Lock()
	c.remoteTUI = nil
	c.mu.Unlock()
	c.tuiResetGen.Add(1)
}

// FormatReport renders a human-readable `#perf` dashboard separating MUD lag from client overhead.
func (c *Collector) FormatReport(sessionName, section string) string {
	snap := c.Snapshot(sessionName)
	sec := strings.ToLower(strings.TrimSpace(section))

	var b strings.Builder
	s := snap.Session
	b.WriteString(fmt.Sprintf("# [perf] Session %q (window %.0fs | cmds=%d lines=%d prompts=%d)\n",
		s.Session, s.UptimeSec, s.CommandsSent, s.LinesReceived, s.PromptsReceived))

	showAll := sec == "" || sec == "all" || sec == "summary"

	if showAll || sec == "mud" || sec == "net" {
		b.WriteString(fmt.Sprintf("  MUD Latency  | Idle RTT:   %s\n", formatHist(s.IdleRTT)))
		b.WriteString(fmt.Sprintf("               | Queued RTT: %s  (MUD Q now=%d peak=%d)\n",
			formatHist(s.QueuedRTT), s.LastMudQueue, s.MaxMudQueue))
	}

	if showAll || sec == "queues" || sec == "queue" {
		if len(s.Queues) == 0 {
			b.WriteString("  Task Queues  | (no queued commands dispatched yet)\n")
		} else {
			b.WriteString(fmt.Sprintf("  Task Queues  | (expired=%d)\n", s.QueueExpired))
			for _, q := range s.Queues {
				b.WriteString(fmt.Sprintf("               | %-9s disp=%-5d flush=%-3d wait: %s\n",
					q.Queue, q.Dispatched, q.Flushed, formatHist(q.Wait)))
			}
		}
	}

	if showAll || sec == "lua" {
		b.WriteString(fmt.Sprintf("  Lua Runtime  | Lock wait:  %s\n", formatHist(s.LuaLockWait)))
		b.WriteString(fmt.Sprintf("               | Call exec:  %s\n", formatHist(s.LuaExec)))
		limit := 5
		if sec == "lua" {
			limit = 8
		}
		if len(s.TopTriggers) > 0 {
			b.WriteString("  Top Triggers |")
			for i, t := range s.TopTriggers {
				if i >= limit {
					break
				}
				if i > 0 {
					b.WriteString("               |")
				}
				b.WriteString(fmt.Sprintf(" %-34s n=%-5d avg=%.2fms max=%.2fms tot=%.1fms\n",
					trimName(t.Name, 34), t.Count, t.AvgMs, t.MaxMs, t.TotalMs))
			}
		}
		if len(s.TopTickers) > 0 {
			b.WriteString("  Top Tickers  |")
			for i, t := range s.TopTickers {
				if i >= limit {
					break
				}
				if i > 0 {
					b.WriteString("               |")
				}
				b.WriteString(fmt.Sprintf(" %-34s n=%-5d avg=%.2fms max=%.2fms tot=%.1fms\n",
					trimName(t.Name, 34), t.Count, t.AvgMs, t.MaxMs, t.TotalMs))
			}
		}
		if sec == "lua" && len(s.TopEvents) > 0 {
			b.WriteString("  Top Events   |")
			for i, t := range s.TopEvents {
				if i >= limit {
					break
				}
				if i > 0 {
					b.WriteString("               |")
				}
				b.WriteString(fmt.Sprintf(" %-34s n=%-5d avg=%.2fms max=%.2fms tot=%.1fms\n",
					trimName(t.Name, 34), t.Count, t.AvgMs, t.MaxMs, t.TotalMs))
			}
		}
	}

	if showAll || sec == "tui" || sec == "map" {
		t := snap.TUI
		b.WriteString(fmt.Sprintf("  TUI & Map    | View():     %s\n", formatHist(t.ViewRender)))
		b.WriteString(fmt.Sprintf("               | Tile map:   %s\n", formatHist(t.MapTileRender)))
		b.WriteString(fmt.Sprintf("               | Text map:   %s\n", formatHist(t.MapTextRender)))
	}

	b.WriteString("  Tip: `#perf [lua|queues|tui|mud|reset]`")
	return b.String()
}

func formatHist(h HistSummary) string {
	if h.Count == 0 {
		return "(no samples)"
	}
	return fmt.Sprintf("n=%-5d p50=%6.2fms p95=%6.2fms max=%6.2fms",
		h.Count, h.P50Ms, h.P95Ms, h.MaxMs)
}

func trimName(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}
