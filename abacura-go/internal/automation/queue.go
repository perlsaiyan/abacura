package automation

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultQueuePriority = 50
	DefaultTaskDuration  = time.Second
)

// QueuePolicy defines a named command queue's priority and insertability predicate.
type QueuePolicy struct {
	Name        string
	Priority    int
	InsertCheck func() bool
}

func (qp QueuePolicy) canInsert() bool {
	if qp.InsertCheck == nil {
		return true
	}
	return qp.InsertCheck()
}

// Task is a single queued command with priority, delay, duration, timeout, and chaining.
type Task struct {
	ID          uint64
	Cmd         string
	Queue       string
	Priority    int
	Duration    time.Duration
	Delay       time.Duration
	Timeout        time.Duration
	Exclusive      bool
	MaxServerQueue int    // if > 0, wait until server-side command queue depth < MaxServerQueue
	WaitFor        string // optional RE2 regex; task waits until an incoming MUD line matches (after WaitPrior is inserted)
	waitForRe      *regexp.Regexp
	QueuedAt       time.Time
	InsertCheck    func() bool `json:"-"`
	WaitPrior      *Task       `json:"-"`
	Inserted       bool
	Tag         string // e.g., "user", "lua", "ai"
}

// RemainingDelay returns how long until this task's initial delay expires.
func (t *Task) RemainingDelay(now time.Time) time.Duration {
	if t.Delay <= 0 {
		return 0
	}
	rem := t.QueuedAt.Add(t.Delay).Sub(now)
	if rem < 0 {
		return 0
	}
	return rem
}

// TimedOut reports whether this task exceeded its timeout.
func (t *Task) TimedOut(now time.Time) bool {
	return t.Timeout > 0 && now.Sub(t.QueuedAt) > t.Timeout
}

// TaskSnapshot is an immutable view of the queue for TUI widgets and AI tools.
type TaskSnapshot struct {
	Tasks            []Task
	NextCommandDelay time.Duration
}

// TaskQueue manages prioritized MUD commands using event-driven timers (zero polling!).
type TaskQueue struct {
	mu              sync.Mutex
	nextID          atomic.Uint64
	hasWaitFor      atomic.Bool
	queues          map[string]QueuePolicy
	tasks           []*Task
	nextCommandTime time.Time
	serverQueueFn   func() int
	inserter        func(cmd string, tag string)
	onChange        func(TaskSnapshot)
	onDispatch      func(queueName string, wait time.Duration)
	onFlush         func(queueName string, dropped int)
	onExpire        func(dropped int)
	wakeup          chan struct{}
}

// NewTaskQueue creates an event-driven priority task queue.
func NewTaskQueue(inserter func(cmd string, tag string), onChange func(TaskSnapshot)) *TaskQueue {
	tq := &TaskQueue{
		queues: map[string]QueuePolicy{
			"priority": {Name: "priority", Priority: 10},
			"heal":     {Name: "heal", Priority: 20},
			"combat":   {Name: "combat", Priority: 30},
			"nco":      {Name: "nco", Priority: 40},
			"any":      {Name: "any", Priority: 50},
			"move":     {Name: "move", Priority: 60},
		},
		inserter: inserter,
		onChange: onChange,
		wakeup:   make(chan struct{}, 1),
	}
	return tq
}

// Run processes queued tasks using exact timer wakeups until ctx is cancelled.
// Unlike the Python 100Hz poller, this sleeps with zero CPU usage when idle.
func (tq *TaskQueue) Run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		nextWait := tq.Step(time.Now())
		if nextWait > 0 {
			timer.Reset(nextWait)
		}

		select {
		case <-ctx.Done():
			return
		case <-tq.wakeup:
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

// Notify wakes the queue runner (e.g., when combat state changes so an InsertCheck may flip true).
func (tq *TaskQueue) Notify() {
	select {
	case tq.wakeup <- struct{}{}:
	default:
	}
}

// NotifyLine checks whether an incoming stripped MUD line satisfies any armed Task.WaitFor
// regex barrier. When no pending task has a WaitFor gate (the common case), this returns
// immediately after a single atomic load with zero locking and zero allocations.
func (tq *TaskQueue) NotifyLine(stripped string) int {
	if !tq.hasWaitFor.Load() {
		return 0
	}
	tq.mu.Lock()
	unlocked := 0
	remaining := false
	for _, t := range tq.tasks {
		if t.waitForRe == nil {
			continue
		}
		// A chained task's wait_for only arms once its predecessor has actually been sent!
		if t.WaitPrior != nil && !t.WaitPrior.Inserted {
			remaining = true
			continue
		}
		if t.waitForRe.MatchString(stripped) {
			t.waitForRe = nil
			unlocked++
		} else {
			remaining = true
		}
	}
	tq.hasWaitFor.Store(remaining)
	tq.mu.Unlock()

	if unlocked > 0 {
		tq.Notify()
	}
	return unlocked
}

func (tq *TaskQueue) updateHasWaitForLocked() {
	for _, t := range tq.tasks {
		if t.waitForRe != nil {
			tq.hasWaitFor.Store(true)
			return
		}
	}
	tq.hasWaitFor.Store(false)
}

// SetQueues replaces the queue policies and re-sorts pending tasks.
func (tq *TaskQueue) SetQueues(policies map[string]QueuePolicy) {
	tq.mu.Lock()
	tq.queues = make(map[string]QueuePolicy, len(policies))
	for k, v := range policies {
		v.Name = k
		tq.queues[k] = v
	}
	tq.sortLocked()
	tq.mu.Unlock()
	tq.Notify()
}

// Add enqueues a single task.
func (tq *TaskQueue) Add(t Task) uint64 {
	tq.mu.Lock()
	if t.Queue == "" {
		t.Queue = "any"
	}
	if t.Priority == 0 {
		t.Priority = DefaultQueuePriority
	}
	if t.Duration < 0 {
		t.Duration = 0
	}
	if t.Exclusive {
		lower := strings.ToLower(t.Cmd)
		for _, existing := range tq.tasks {
			if strings.ToLower(existing.Cmd) == lower {
				tq.mu.Unlock()
				return existing.ID
			}
		}
	}
	if t.WaitFor != "" {
		if re, err := regexp.Compile(t.WaitFor); err == nil {
			t.waitForRe = re
		}
	}
	t.ID = tq.nextID.Add(1)
	t.QueuedAt = time.Now()
	t.Inserted = false
	taskPtr := &t
	tq.tasks = append(tq.tasks, taskPtr)
	if taskPtr.waitForRe != nil {
		tq.hasWaitFor.Store(true)
	}
	tq.sortLocked()
	snap := tq.snapshotLocked(time.Now())
	tq.mu.Unlock()

	tq.emitChange(snap)
	tq.Notify()
	return taskPtr.ID
}

// AddChain enqueues tasks sequentially so each waits for the previous task to execute.
func (tq *TaskQueue) AddChain(tasks ...Task) []uint64 {
	tq.mu.Lock()
	now := time.Now()
	ids := make([]uint64, 0, len(tasks))
	var prior *Task
	for _, t := range tasks {
		if t.Queue == "" {
			t.Queue = "any"
		}
		if t.Priority == 0 {
			t.Priority = DefaultQueuePriority
		}
		if t.WaitFor != "" {
			if re, err := regexp.Compile(t.WaitFor); err == nil {
				t.waitForRe = re
			}
		}
		t.ID = tq.nextID.Add(1)
		t.QueuedAt = now
		t.Inserted = false
		t.WaitPrior = prior
		ptr := &t
		tq.tasks = append(tq.tasks, ptr)
		if ptr.waitForRe != nil {
			tq.hasWaitFor.Store(true)
		}
		prior = ptr
		ids = append(ids, ptr.ID)
	}
	tq.sortLocked()
	snap := tq.snapshotLocked(now)
	tq.mu.Unlock()

	tq.emitChange(snap)
	tq.Notify()
	return ids
}

// Flush clears either all tasks (if queueName == "") or tasks in a specific queue.
func (tq *TaskQueue) Flush(queueName string) int {
	tq.mu.Lock()
	removed := 0
	if queueName == "" {
		removed = len(tq.tasks)
		tq.tasks = nil
		tq.hasWaitFor.Store(false)
	} else {
		lower := strings.ToLower(queueName)
		drop := make(map[*Task]struct{})
		for _, t := range tq.tasks {
			if strings.ToLower(t.Queue) == lower {
				drop[t] = struct{}{}
			}
		}
		removed = len(drop)
		tq.removeSetLocked(drop)
	}
	snap := tq.snapshotLocked(time.Now())
	onFlush := tq.onFlush
	tq.mu.Unlock()

	if removed > 0 {
		if onFlush != nil {
			onFlush(queueName, removed)
		}
		tq.emitChange(snap)
	}
	return removed
}

// FlushByTag removes all pending tasks with the given tag (used by AI panic kill-switch!).
func (tq *TaskQueue) FlushByTag(tag string) int {
	tq.mu.Lock()
	drop := make(map[*Task]struct{})
	for _, t := range tq.tasks {
		if t.Tag == tag {
			drop[t] = struct{}{}
		}
	}
	removed := len(drop)
	if removed > 0 {
		tq.removeSetLocked(drop)
	}
	snap := tq.snapshotLocked(time.Now())
	onFlush := tq.onFlush
	tq.mu.Unlock()

	if removed > 0 {
		if onFlush != nil {
			onFlush("tag:"+tag, removed)
		}
		tq.emitChange(snap)
	}
	return removed
}

// RemoveByCmd removes all pending tasks whose command matches cmd (case-insensitive).
func (tq *TaskQueue) RemoveByCmd(cmd string) int {
	lower := strings.ToLower(strings.TrimSpace(cmd))
	if lower == "" {
		return 0
	}
	tq.mu.Lock()
	drop := make(map[*Task]struct{})
	for _, t := range tq.tasks {
		if strings.ToLower(strings.TrimSpace(t.Cmd)) == lower {
			drop[t] = struct{}{}
		}
	}
	removed := len(drop)
	if removed > 0 {
		tq.removeSetLocked(drop)
	}
	snap := tq.snapshotLocked(time.Now())
	onFlush := tq.onFlush
	tq.mu.Unlock()

	if removed > 0 {
		if onFlush != nil {
			onFlush("cmd", removed)
		}
		tq.emitChange(snap)
	}
	return removed
}

// SetMetricsHooks attaches optional instrumentation callbacks for task dispatch, flush, and expiry.
func (tq *TaskQueue) SetMetricsHooks(onDispatch func(queueName string, wait time.Duration), onFlush func(queueName string, dropped int), onExpire func(dropped int)) {
	tq.mu.Lock()
	tq.onDispatch = onDispatch
	tq.onFlush = onFlush
	tq.onExpire = onExpire
	tq.mu.Unlock()
}

// SetServerQueueFunc registers a callback returning the server-side command queue depth
// (e.g. Kallisti's MSDP QUEUE variable) so tasks with MaxServerQueue never overflow server lag queues.
func (tq *TaskQueue) SetServerQueueFunc(fn func() int) {
	tq.mu.Lock()
	tq.serverQueueFn = fn
	tq.mu.Unlock()
	tq.Notify()
}

// SetQueueCheck attaches an InsertCheck predicate to a named queue (e.g. non-combat check on "nco").
func (tq *TaskQueue) SetQueueCheck(queueName string, fn func() bool) {
	lower := strings.ToLower(queueName)
	tq.mu.Lock()
	if pol, ok := tq.queues[lower]; ok {
		pol.InsertCheck = fn
		tq.queues[lower] = pol
	}
	tq.mu.Unlock()
	tq.Notify()
}

// Snapshot returns a copy of current queue state.
func (tq *TaskQueue) Snapshot() TaskSnapshot {
	tq.mu.Lock()
	defer tq.mu.Unlock()
	return tq.snapshotLocked(time.Now())
}

// Step executes any immediately ready tasks at `now` and returns the exact duration
// until the next timed event (0 if nothing is waiting on a clock).
func (tq *TaskQueue) Step(now time.Time) time.Duration {
	type readyCmd struct {
		cmd   string
		tag   string
		queue string
		wait  time.Duration
	}
	var toRun []readyCmd
	var changed bool
	var expiredCount int

	tq.mu.Lock()

	// Remove timed-out tasks first.
	expired := make(map[*Task]struct{})
	for _, t := range tq.tasks {
		if t.TimedOut(now) {
			expired[t] = struct{}{}
		}
	}
	if len(expired) > 0 {
		expiredCount = len(expired)
		tq.removeSetLocked(expired)
		changed = true
	}

	// Execute ready tasks while command cooldown allows.
	for !now.Before(tq.nextCommandTime) {
		idx := tq.findNextReadyLocked(now)
		if idx < 0 {
			break
		}
		t := tq.tasks[idx]
		tq.tasks = append(tq.tasks[:idx], tq.tasks[idx+1:]...)
		t.Inserted = true
		changed = true
		readyAt := t.QueuedAt
		if t.Delay > 0 {
			readyAt = readyAt.Add(t.Delay)
		}
		wait := now.Sub(readyAt)
		if wait < 0 {
			wait = 0
		}
		toRun = append(toRun, readyCmd{cmd: t.Cmd, tag: t.Tag, queue: t.Queue, wait: wait})
		if t.Duration > 0 {
			tq.nextCommandTime = now.Add(t.Duration)
		}
	}

	nextWait := tq.computeNextWakeupLocked(now)
	var snap TaskSnapshot
	if changed {
		snap = tq.snapshotLocked(now)
	}
	inserter := tq.inserter
	onDispatch := tq.onDispatch
	onExpire := tq.onExpire
	tq.mu.Unlock()

	if expiredCount > 0 && onExpire != nil {
		onExpire(expiredCount)
	}
	if inserter != nil {
		for _, item := range toRun {
			if onDispatch != nil {
				onDispatch(item.queue, item.wait)
			}
			inserter(item.cmd, item.tag)
		}
	} else if onDispatch != nil {
		for _, item := range toRun {
			onDispatch(item.queue, item.wait)
		}
	}
	if changed {
		tq.emitChange(snap)
	}
	return nextWait
}

func (tq *TaskQueue) queuePriorityLocked(name string) QueuePolicy {
	if qp, ok := tq.queues[strings.ToLower(name)]; ok {
		return qp
	}
	return QueuePolicy{Name: name, Priority: DefaultQueuePriority}
}

func (tq *TaskQueue) sortLocked() {
	sort.SliceStable(tq.tasks, func(i, j int) bool {
		pi := tq.queuePriorityLocked(tq.tasks[i].Queue).Priority
		pj := tq.queuePriorityLocked(tq.tasks[j].Queue).Priority
		if pi != pj {
			return pi < pj
		}
		if tq.tasks[i].Priority != tq.tasks[j].Priority {
			return tq.tasks[i].Priority < tq.tasks[j].Priority
		}
		return tq.tasks[i].ID < tq.tasks[j].ID
	})
}

func (tq *TaskQueue) findNextReadyLocked(now time.Time) int {
	srvQ := 0
	if tq.serverQueueFn != nil {
		srvQ = tq.serverQueueFn()
	}
	for i, t := range tq.tasks {
		if t.RemainingDelay(now) > 0 {
			continue
		}
		if t.MaxServerQueue > 0 && srvQ >= t.MaxServerQueue {
			continue
		}
		if !tq.queuePriorityLocked(t.Queue).canInsert() {
			continue
		}
		if t.InsertCheck != nil && !t.InsertCheck() {
			continue
		}
		if t.WaitPrior != nil && !t.WaitPrior.Inserted {
			continue
		}
		if t.waitForRe != nil {
			continue
		}
		return i
	}
	return -1
}

func (tq *TaskQueue) computeNextWakeupLocked(now time.Time) time.Duration {
	if len(tq.tasks) == 0 {
		return 0
	}
	var earliest time.Duration
	update := func(d time.Duration) {
		if d <= 0 {
			return
		}
		if earliest == 0 || d < earliest {
			earliest = d
		}
	}
	if tq.nextCommandTime.After(now) {
		update(tq.nextCommandTime.Sub(now))
	}
	for _, t := range tq.tasks {
		if rem := t.RemainingDelay(now); rem > 0 {
			update(rem)
		}
		if t.Timeout > 0 {
			remTimeout := t.QueuedAt.Add(t.Timeout).Sub(now)
			update(remTimeout)
		}
	}
	return earliest
}

func (tq *TaskQueue) removeSetLocked(drop map[*Task]struct{}) {
	kept := tq.tasks[:0]
	for _, t := range tq.tasks {
		if _, ok := drop[t]; ok {
			continue
		}
		if t.WaitPrior != nil {
			if _, droppedPrior := drop[t.WaitPrior]; droppedPrior {
				t.WaitPrior = nil
			}
		}
		kept = append(kept, t)
	}
	tq.tasks = kept
	tq.updateHasWaitForLocked()
}

func (tq *TaskQueue) snapshotLocked(now time.Time) TaskSnapshot {
	out := make([]Task, len(tq.tasks))
	for i, t := range tq.tasks {
		out[i] = *t
	}
	var delay time.Duration
	if tq.nextCommandTime.After(now) {
		delay = tq.nextCommandTime.Sub(now)
	}
	return TaskSnapshot{
		Tasks:            out,
		NextCommandDelay: delay,
	}
}

func (tq *TaskQueue) emitChange(snap TaskSnapshot) {
	if tq.onChange != nil {
		tq.onChange(snap)
	}
}
