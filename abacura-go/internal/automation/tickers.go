package automation

import (
	"container/heap"
	"context"
	"fmt"
	"sync"
	"time"
)

// Ticker schedules a recurring or one-shot callback without busy polling.
type Ticker struct {
	ID       string
	Name     string
	Source   string
	Interval time.Duration
	Repeats  int // < 0 means infinite; 1 means one-shot
	NextTick time.Time
	Callback func()
	index    int
}

type tickerHeap []*Ticker

func (h tickerHeap) Len() int           { return len(h) }
func (h tickerHeap) Less(i, j int) bool { return h[i].NextTick.Before(h[j].NextTick) }
func (h tickerHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *tickerHeap) Push(x any) {
	t := x.(*Ticker)
	t.index = len(*h)
	*h = append(*h, t)
}
func (h *tickerHeap) Pop() any {
	old := *h
	n := len(old)
	t := old[n-1]
	old[n-1] = nil
	t.index = -1
	*h = old[:n-1]
	return t
}

// TickerManager runs all session tickers off a single min-heap and time.Timer.
type TickerManager struct {
	mu     sync.Mutex
	h      tickerHeap
	nextID int
	wakeup chan struct{}
}

func NewTickerManager() *TickerManager {
	return &TickerManager{
		wakeup: make(chan struct{}, 1),
	}
}

// Add registers a ticker (replacing any existing ticker with the same non-empty Name).
func (tm *TickerManager) Add(t *Ticker) string {
	if t.Interval <= 0 {
		t.Interval = time.Second
	}
	tm.mu.Lock()
	if t.ID == "" {
		tm.nextID++
		t.ID = fmt.Sprintf("tkr-%d", tm.nextID)
	}
	if t.Name != "" {
		for i := 0; i < len(tm.h); i++ {
			if tm.h[i].Name == t.Name {
				heap.Remove(&tm.h, i)
				break
			}
		}
	}
	if t.NextTick.IsZero() {
		t.NextTick = time.Now().Add(t.Interval)
	}
	heap.Push(&tm.h, t)
	tm.mu.Unlock()
	tm.notify()
	return t.ID
}

// Remove deletes a ticker by ID or Name.
func (tm *TickerManager) Remove(idOrName string) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for i, t := range tm.h {
		if t.ID == idOrName || (t.Name != "" && t.Name == idOrName) {
			heap.Remove(&tm.h, i)
			tm.notify()
			return true
		}
	}
	return false
}

// RemoveBySource removes all tickers created by a source (e.g., on Lua hot-reload).
func (tm *TickerManager) RemoveBySource(source string) int {
	tm.mu.Lock()
	removed := 0
	for i := len(tm.h) - 1; i >= 0; i-- {
		if tm.h[i].Source == source {
			heap.Remove(&tm.h, i)
			removed++
		}
	}
	tm.mu.Unlock()
	if removed > 0 {
		tm.notify()
	}
	return removed
}

// List returns a snapshot of active tickers.
func (tm *TickerManager) List() []*Ticker {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	out := make([]*Ticker, len(tm.h))
	copy(out, tm.h)
	return out
}

// Run sleeps until the earliest scheduled ticker fires, then executes callbacks outside the lock.
func (tm *TickerManager) Run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		var due []*Ticker
		var wait time.Duration

		now := time.Now()
		tm.mu.Lock()
		for len(tm.h) > 0 && !tm.h[0].NextTick.After(now) {
			t := heap.Pop(&tm.h).(*Ticker)
			due = append(due, t)
			if t.Repeats < 0 {
				t.NextTick = now.Add(t.Interval)
				heap.Push(&tm.h, t)
			} else if t.Repeats > 1 {
				t.Repeats--
				t.NextTick = now.Add(t.Interval)
				heap.Push(&tm.h, t)
			}
		}
		if len(tm.h) > 0 {
			wait = tm.h[0].NextTick.Sub(now)
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
		}
		tm.mu.Unlock()

		for _, t := range due {
			if t.Callback != nil {
				t.Callback()
			}
		}

		if wait > 0 {
			timer.Reset(wait)
		}

		select {
		case <-ctx.Done():
			return
		case <-tm.wakeup:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}

func (tm *TickerManager) notify() {
	select {
	case tm.wakeup <- struct{}{}:
	default:
	}
}
