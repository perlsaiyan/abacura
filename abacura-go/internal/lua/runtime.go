package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	glua "github.com/yuin/gopher-lua"

	"github.com/perlsaiyan/abacura/abacura-go/internal/atlas"
	"github.com/perlsaiyan/abacura/abacura-go/internal/automation"
	"github.com/perlsaiyan/abacura/abacura-go/internal/bestiary"
	"github.com/perlsaiyan/abacura/abacura-go/internal/perf"
)

// Host provides the session capabilities exposed to the sandboxed Lua VM.
type Host interface {
	SessionName() string
	IsConnected() bool
	SendRawCommand(cmd string)
	HandleInput(line string)
	OutputClient(text string)
	AddTrigger(t *automation.Trigger) (string, error)
	RemoveTriggersBySource(source string) int
	SetAlias(a *automation.Alias)
	RemoveAliasesBySource(source string) int
	RegisterCommand(cmd *automation.Command)
	RemoveCommandsBySource(source string) int
	AddTicker(t *automation.Ticker) string
	RemoveTickersBySource(source string) int
	SubscribeEvent(eventType, source string, fn func(payload any))
	UnsubscribeEventsBySource(source string) int
	EnqueueTask(t automation.Task) uint64
	EnqueueChain(tasks ...automation.Task) []uint64
	FlushQueue(queueName string) int
	RemoveQueuedCmd(cmd string) int
	QueueLen(queueName string) int
	GMCPValue(pkg string) (any, bool)
	GMCPItems(location string) []map[string]any
	SendGMCP(pkg string, payload any) error
	MSDPValue(variable string) (any, bool)
	GetKV(key string) (string, bool, error)
	SetKV(key, val string) error
	GetScopedKV(scope, key string) (string, bool, error)
	SetScopedKV(scope, key, val string) error
	ListSessions() []string
	SendToSession(sessionName, line string) error
	World() *atlas.World
	Bestiary() *bestiary.Registry
	CurrentRoomContext() string
	CharName() string
	CharLevel() int
	SetCustomPanel(id, side, title string, lines []string, order int, source string)
	ClearCustomPanel(id string)
	ClearCustomPanelsBySource(source string) int
}

// Runtime wraps a sandboxed per-session gopher-lua state with hot-reload and live REPL.
type Runtime struct {
	mu            sync.Mutex
	L             *glua.LState
	host          Host
	metrics       *perf.SessionMetrics
	callTimeout   time.Duration
	currentSource string
	loadedFiles   map[string]time.Time
	watcher       *fsnotify.Watcher
	watchStop     chan struct{}
	inputCh       chan string
	inputStop     chan struct{}
	inputClosed   bool
}

// NewRuntime creates a sandboxed Lua runtime (no os/io/package escape) bound to host.
func NewRuntime(host Host) *Runtime {
	L := glua.NewState(glua.Options{
		SkipOpenLibs: true,
	})
	// Open only safe standard libraries (omit os, io, package, debug).
	for _, pair := range []struct {
		name string
		fn   glua.LGFunction
	}{
		{glua.LoadLibName, openSafeBase},
		{glua.TabLibName, glua.OpenTable},
		{glua.StringLibName, glua.OpenString},
		{glua.MathLibName, glua.OpenMath},
		{glua.CoroutineLibName, glua.OpenCoroutine},
	} {
		L.Push(L.NewFunction(pair.fn))
		L.Push(glua.LString(pair.name))
		L.Call(1, 0)
	}

	rt := &Runtime{
		L:           L,
		host:        host,
		callTimeout: 2 * time.Second,
		loadedFiles: make(map[string]time.Time),
		inputCh:     make(chan string, 64),
		inputStop:   make(chan struct{}),
	}
	go rt.inputLoop()
	rt.registerAPI()
	return rt
}

func (rt *Runtime) inputLoop() {
	for {
		select {
		case <-rt.inputStop:
			return
		case line := <-rt.inputCh:
			if rt.host != nil {
				rt.host.HandleInput(line)
			}
		}
	}
}

// openSafeBase opens Lua base functions while stripping dangerous file/bytecode loaders.
func openSafeBase(L *glua.LState) int {
	glua.OpenBase(L)
	for _, blocked := range []string{"dofile", "loadfile", "load", "loadstring"} {
		L.SetGlobal(blocked, glua.LNil)
	}
	return 0
}

// Extend lets a pluggable MUD adapter register additional globals in this VM under lock.
func (rt *Runtime) Extend(fn func(L *glua.LState)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.L != nil && fn != nil {
		fn(rt.L)
	}
}

// Close shuts down the watcher, async input dispatcher, and closes the Lua VM.
func (rt *Runtime) Close() {
	rt.mu.Lock()
	if !rt.inputClosed && rt.inputStop != nil {
		rt.inputClosed = true
		close(rt.inputStop)
	}
	if rt.watchStop != nil {
		close(rt.watchStop)
		rt.watchStop = nil
	}
	if rt.watcher != nil {
		_ = rt.watcher.Close()
		rt.watcher = nil
	}
	if rt.L != nil {
		rt.L.Close()
		rt.L = nil
	}
	rt.mu.Unlock()
}

// canonicalScriptPath resolves path to its absolute, symlink-evaluated canonical path
// so symlinked script directories (e.g. ~/.config/abacura/scripts -> ~/git/abacura-scripts)
// match consistently across LoadFile, ReloadAll, and fsnotify events.
func canonicalScriptPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

// LoadFile loads (or hot-reloads) a Lua script file, unregistering any previous
// triggers/aliases/commands/tickers/events owned by that file first.
func (rt *Runtime) LoadFile(path string) error {
	absPath, err := canonicalScriptPath(path)
	if err != nil {
		return err
	}
	srcBytes, err := os.ReadFile(absPath)
	if err != nil {
		return fmt.Errorf("read lua script %s: %w", absPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return err
	}

	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.L == nil {
		return fmt.Errorf("lua runtime closed")
	}

	// Clean up prior registrations from this file before re-executing.
	rt.cleanupSource(absPath)
	rt.currentSource = absPath
	defer func() { rt.currentSource = "" }()

	if err := rt.runWithTimeout(func() error {
		fn, err := rt.L.LoadString(string(srcBytes))
		if err != nil {
			return err
		}
		rt.L.Push(fn)
		return rt.L.PCall(0, 0, nil)
	}); err != nil {
		return fmt.Errorf("lua %s: %w", filepath.Base(absPath), err)
	}

	rt.loadedFiles[absPath] = info.ModTime()
	return nil
}

// LoadString executes Lua source associated with a logical source name (great for AI-authored scripts).
func (rt *Runtime) LoadString(sourceName, code string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.L == nil {
		return fmt.Errorf("lua runtime closed")
	}

	rt.cleanupSource(sourceName)
	rt.currentSource = sourceName
	defer func() { rt.currentSource = "" }()

	return rt.runWithTimeout(func() error {
		fn, err := rt.L.LoadString(code)
		if err != nil {
			return err
		}
		rt.L.Push(fn)
		return rt.L.PCall(0, 0, nil)
	})
}

// LoadDir loads all *.lua files in dir (non-recursive, sorted).
func (rt *Runtime) LoadDir(dir string) []error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []error{err}
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lua") || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		if err := rt.LoadFile(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// ReloadAll reloads all previously loaded Lua files that changed on disk (or all if force=true).
func (rt *Runtime) ReloadAll(force bool) (reloaded []string, errs []error) {
	rt.mu.Lock()
	files := make(map[string]time.Time, len(rt.loadedFiles))
	for k, v := range rt.loadedFiles {
		files[k] = v
	}
	rt.mu.Unlock()

	for path, prevMod := range files {
		info, err := os.Stat(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !force && !info.ModTime().After(prevMod) {
			continue
		}
		if err := rt.LoadFile(path); err != nil {
			errs = append(errs, err)
		} else {
			reloaded = append(reloaded, path)
		}
	}
	sort.Strings(reloaded)
	return reloaded, errs
}

// WatchDirs watches directories with fsnotify (resolving symlinks) and automatically
// hot-reloads modified .lua files. Safe to call again on `#reload` to re-arm watches.
func (rt *Runtime) WatchDirs(dirs []string, onReload func(path string, err error)) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	added := 0
	for _, d := range dirs {
		if d == "" {
			continue
		}
		target, err := canonicalScriptPath(d)
		if err != nil || seen[target] {
			continue
		}
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			if err := w.Add(target); err == nil {
				seen[target] = true
				added++
			}
		}
	}
	if added == 0 {
		_ = w.Close()
		return nil
	}

	stop := make(chan struct{})
	rt.mu.Lock()
	if rt.watchStop != nil {
		close(rt.watchStop)
	}
	if rt.watcher != nil {
		_ = rt.watcher.Close()
	}
	rt.watcher = w
	rt.watchStop = stop
	rt.mu.Unlock()

	go func() {
		// Trailing-edge debounce rapid editor truncate+write/rename bursts so we never
		// hot-reload an empty 0-byte file mid-write and drop the subsequent write event!
		const debounceWindow = 150 * time.Millisecond
		pending := make(map[string]*time.Timer)
		ready := make(chan string, 32)
		stopTimers := func() {
			for k, t := range pending {
				t.Stop()
				delete(pending, k)
			}
		}
		defer stopTimers()

		for {
			select {
			case <-stop:
				return
			case canon := <-ready:
				delete(pending, canon)
				if _, statErr := os.Stat(canon); statErr != nil {
					continue
				}
				err := rt.LoadFile(canon)
				if onReload != nil {
					onReload(canon, err)
				}
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if !strings.HasSuffix(ev.Name, ".lua") {
					continue
				}
				if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) == 0 {
					continue
				}
				// Skip deletes or mid-rename transient events where the file doesn't exist yet.
				if _, statErr := os.Stat(ev.Name); statErr != nil {
					continue
				}
				canon, err := canonicalScriptPath(ev.Name)
				if err != nil {
					continue
				}
				base := filepath.Base(canon)
				if strings.HasPrefix(base, "_") {
					// Underscore-prefixed scripts are opt-in per-session; only hot-reload if this session loaded it.
					rt.mu.Lock()
					_, loaded := rt.loadedFiles[canon]
					rt.mu.Unlock()
					if !loaded {
						continue
					}
				}
				if prev, ok := pending[canon]; ok {
					prev.Stop()
				}
				c := canon
				pending[c] = time.AfterFunc(debounceWindow, func() {
					select {
					case ready <- c:
					case <-stop:
					}
				})
			case _, ok := <-w.Errors:
				if !ok {
					return
				}
			}
		}
	}()
	return nil
}

// Eval evaluates a live REPL expression or statement (backing `## <code>`).
func (rt *Runtime) Eval(code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", nil
	}

	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.L == nil {
		return "", fmt.Errorf("lua runtime closed")
	}

	rt.currentSource = "repl"
	defer func() { rt.currentSource = "" }()

	var result string
	err := rt.runWithTimeout(func() error {
		top := rt.L.GetTop()
		defer rt.L.SetTop(top)

		// First try as an expression (`return <code>`) so `## 2 + 2` returns "4".
		fn, err := rt.L.LoadString("return " + code)
		if err != nil {
			// Fall back to executing as a statement block.
			fn, err = rt.L.LoadString(code)
			if err != nil {
				return err
			}
		}
		rt.L.Push(fn)
		if err := rt.L.PCall(0, glua.MultRet, nil); err != nil {
			return err
		}
		nret := rt.L.GetTop() - top
		if nret <= 0 {
			return nil
		}
		parts := make([]string, 0, nret)
		for i := 1; i <= nret; i++ {
			v := rt.L.Get(top + i)
			if v != glua.LNil || nret > 1 {
				parts = append(parts, FormatLValue(v))
			}
		}
		result = strings.Join(parts, "\t")
		return nil
	})
	return result, err
}

// SetMetrics attaches a per-session perf collector for lock wait and callback timing.
func (rt *Runtime) SetMetrics(m *perf.SessionMetrics) {
	rt.mu.Lock()
	rt.metrics = m
	rt.mu.Unlock()
}

func (rt *Runtime) lockTimed() *perf.SessionMetrics {
	t0 := time.Now()
	rt.mu.Lock()
	m := rt.metrics
	if m != nil {
		m.RecordLuaLockWait(time.Since(t0))
	}
	return m
}

func formatLuaLabel(src, name string) string {
	base := src
	if base != "" {
		base = filepath.Base(base)
	}
	if name != "" && base != "" {
		return base + ":" + name
	}
	if name != "" {
		return name
	}
	if base != "" {
		return base
	}
	return "(inline)"
}

// CallFunc invokes a Lua function safely under the VM lock and timeout.
func (rt *Runtime) CallFunc(fn *glua.LFunction, args ...glua.LValue) error {
	rt.lockTimed()
	defer rt.mu.Unlock()
	if rt.L == nil {
		return nil
	}
	return rt.runWithTimeout(func() error {
		return rt.L.CallByParam(glua.P{
			Fn:      fn,
			NRet:    0,
			Protect: true,
		}, args...)
	})
}

func (rt *Runtime) callTrigger(label string, fn *glua.LFunction, ctx *automation.LineContext, matches []string) error {
	m := rt.lockTimed()
	start := time.Now()
	if rt.L == nil {
		rt.mu.Unlock()
		return nil
	}
	mtbl := rt.L.NewTable()
	for i, match := range matches {
		mtbl.RawSetInt(i, glua.LString(match))
	}
	ctbl := rt.L.NewTable()
	ctbl.RawSetString("raw", glua.LString(ctx.Raw))
	ctbl.RawSetString("stripped", glua.LString(ctx.Stripped))
	ctbl.RawSetString("gag", rt.L.NewFunction(func(L *glua.LState) int {
		ctx.Gag = true
		return 0
	}))
	err := rt.runWithTimeout(func() error {
		return rt.L.CallByParam(glua.P{
			Fn:      fn,
			NRet:    0,
			Protect: true,
		}, mtbl, ctbl)
	})
	dur := time.Since(start)
	rt.mu.Unlock()
	if m != nil {
		m.RecordLuaTrigger(label, dur)
	}
	return err
}

func (rt *Runtime) callTicker(label string, fn *glua.LFunction) error {
	m := rt.lockTimed()
	start := time.Now()
	if rt.L == nil {
		rt.mu.Unlock()
		return nil
	}
	err := rt.runWithTimeout(func() error {
		return rt.L.CallByParam(glua.P{
			Fn:      fn,
			NRet:    0,
			Protect: true,
		})
	})
	dur := time.Since(start)
	rt.mu.Unlock()
	if m != nil {
		m.RecordLuaTicker(label, dur)
	}
	return err
}

// ValidateSyntax checks whether Lua source compiles cleanly without executing it (used by AI authoring).
func ValidateSyntax(code string) error {
	L := glua.NewState(glua.Options{SkipOpenLibs: true})
	defer L.Close()
	_, err := L.LoadString(code)
	return err
}

func (rt *Runtime) runWithTimeout(fn func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), rt.callTimeout)
	defer cancel()
	rt.L.SetContext(ctx)
	defer rt.L.RemoveContext()
	return fn()
}

func (rt *Runtime) cleanupSource(source string) {
	if source == "" || rt.host == nil {
		return
	}
	rt.host.RemoveTriggersBySource(source)
	rt.host.RemoveAliasesBySource(source)
	rt.host.RemoveCommandsBySource(source)
	rt.host.RemoveTickersBySource(source)
	rt.host.UnsubscribeEventsBySource(source)
	rt.host.ClearCustomPanelsBySource(source)
}

func (rt *Runtime) registerAPI() {
	L := rt.L

	L.SetGlobal("send", L.NewFunction(func(L *glua.LState) int {
		cmd := L.CheckString(1)
		rt.host.SendRawCommand(cmd)
		return 0
	}))

	L.SetGlobal("input", L.NewFunction(func(L *glua.LState) int {
		line := L.CheckString(1)
		// Dispatch asynchronously in FIFO order so re-entrant #commands from inside
		// a Lua callback never deadlock rt.mu!
		if !rt.inputClosed {
			select {
			case rt.inputCh <- line:
			default:
				go rt.host.HandleInput(line)
			}
		}
		return 0
	}))

	L.SetGlobal("output", L.NewFunction(func(L *glua.LState) int {
		msg := L.CheckString(1)
		rt.host.OutputClient(msg)
		return 0
	}))

	L.SetGlobal("print", L.NewFunction(func(L *glua.LState) int {
		top := L.GetTop()
		parts := make([]string, 0, top)
		for i := 1; i <= top; i++ {
			parts = append(parts, FormatLValue(L.Get(i)))
		}
		rt.host.OutputClient(strings.Join(parts, "\t"))
		return 0
	}))

	// on_action(pattern, fn, [opts]) -> trigger_id
	L.SetGlobal("on_action", L.NewFunction(func(L *glua.LState) int {
		pattern := L.CheckString(1)
		fn := L.CheckFunction(2)
		var name string
		var priority int
		var color bool
		if tbl := L.OptTable(3, nil); tbl != nil {
			if v := tbl.RawGetString("name"); v != glua.LNil {
				name = v.String()
			}
			if v, ok := tbl.RawGetString("priority").(glua.LNumber); ok {
				priority = int(v)
			}
			if v, ok := tbl.RawGetString("color").(glua.LBool); ok {
				color = bool(v)
			}
		}

		src := rt.currentSource
		label := formatLuaLabel(src, name)
		id, err := rt.host.AddTrigger(&automation.Trigger{
			Name:     name,
			Source:   src,
			Pattern:  pattern,
			Priority: priority,
			Color:    color,
			Callback: func(ctx *automation.LineContext, matches []string) {
				if err := rt.callTrigger(label, fn, ctx, matches); err != nil {
					rt.host.OutputClient(fmt.Sprintf("[lua trigger error] %v", err))
				}
			},
		})
		if err != nil {
			L.RaiseError("on_action: %v", err)
			return 0
		}
		L.Push(glua.LString(id))
		return 1
	}))

	// on_event(eventType, fn)
	L.SetGlobal("on_event", L.NewFunction(func(L *glua.LState) int {
		eventType := L.CheckString(1)
		fn := L.CheckFunction(2)
		src := rt.currentSource
		evLabel := formatLuaLabel(src, eventType)
		rt.host.SubscribeEvent(eventType, src, func(payload any) {
			m := rt.lockTimed()
			start := time.Now()
			if rt.L == nil {
				rt.mu.Unlock()
				return
			}
			lval := GoToLua(rt.L, payload)
			err := rt.runWithTimeout(func() error {
				return rt.L.CallByParam(glua.P{
					Fn:      fn,
					NRet:    0,
					Protect: true,
				}, lval)
			})
			dur := time.Since(start)
			rt.mu.Unlock()
			if m != nil {
				m.RecordLuaEvent(evLabel, dur)
			}
			if err != nil {
				rt.host.OutputClient(fmt.Sprintf("[lua event %s error] %v", eventType, err))
			}
		})
		return 0
	}))

	// on_alias(name, expansion_or_fn)
	L.SetGlobal("on_alias", L.NewFunction(func(L *glua.LState) int {
		name := L.CheckString(1)
		v := L.CheckAny(2)
		a := &automation.Alias{
			Name:   name,
			Source: rt.currentSource,
		}
		switch tv := v.(type) {
		case glua.LString:
			a.Expansion = string(tv)
		case *glua.LFunction:
			a.Callback = func(args string) error {
				return rt.CallFunc(tv, glua.LString(args))
			}
		default:
			L.ArgError(2, "expected string or function")
			return 0
		}
		rt.host.SetAlias(a)
		return 0
	}))

	// on_command(name, fn, [description])
	L.SetGlobal("on_command", L.NewFunction(func(L *glua.LState) int {
		name := L.CheckString(1)
		fn := L.CheckFunction(2)
		desc := L.OptString(3, "Lua command")
		rt.host.RegisterCommand(&automation.Command{
			Name:        name,
			Description: desc,
			Source:      rt.currentSource,
			Handler: func(args string) error {
				return rt.CallFunc(fn, glua.LString(args))
			},
		})
		return 0
	}))

	// every(seconds, fn, [name]) -> ticker_id
	L.SetGlobal("every", L.NewFunction(func(L *glua.LState) int {
		secs := float64(L.CheckNumber(1))
		fn := L.CheckFunction(2)
		name := L.OptString(3, "")
		label := formatLuaLabel(rt.currentSource, name)
		id := rt.host.AddTicker(&automation.Ticker{
			Name:     name,
			Source:   rt.currentSource,
			Interval: time.Duration(secs * float64(time.Second)),
			Repeats:  -1,
			Callback: func() {
				if err := rt.callTicker(label, fn); err != nil {
					rt.host.OutputClient(fmt.Sprintf("[lua ticker error] %v", err))
				}
			},
		})
		L.Push(glua.LString(id))
		return 1
	}))

	// after(seconds, fn, [name]) -> ticker_id (one-shot)
	L.SetGlobal("after", L.NewFunction(func(L *glua.LState) int {
		secs := float64(L.CheckNumber(1))
		fn := L.CheckFunction(2)
		name := L.OptString(3, "")
		label := formatLuaLabel(rt.currentSource, name)
		id := rt.host.AddTicker(&automation.Ticker{
			Name:     name,
			Source:   rt.currentSource,
			Interval: time.Duration(secs * float64(time.Second)),
			Repeats:  1,
			Callback: func() {
				if err := rt.callTicker(label, fn); err != nil {
					rt.host.OutputClient(fmt.Sprintf("[lua timer error] %v", err))
				}
			},
		})
		L.Push(glua.LString(id))
		return 1
	}))

	// queue module
	qTbl := L.NewTable()
	qTbl.RawSetString("add", L.NewFunction(func(L *glua.LState) int {
		cmd := L.CheckString(1)
		task := automation.Task{
			Cmd:      cmd,
			Queue:    "any",
			Priority: automation.DefaultQueuePriority,
			Duration: automation.DefaultTaskDuration,
			Tag:      "lua",
		}
		if opts := L.OptTable(2, nil); opts != nil {
			if v := opts.RawGetString("q"); v != glua.LNil {
				task.Queue = v.String()
			}
			if v, ok := opts.RawGetString("priority").(glua.LNumber); ok {
				task.Priority = int(v)
			}
			if v, ok := opts.RawGetString("dur").(glua.LNumber); ok {
				task.Duration = time.Duration(float64(v) * float64(time.Second))
			}
			if v, ok := opts.RawGetString("delay").(glua.LNumber); ok {
				task.Delay = time.Duration(float64(v) * float64(time.Second))
			}
			if v, ok := opts.RawGetString("timeout").(glua.LNumber); ok && v > 0 {
				task.Timeout = time.Duration(float64(v) * float64(time.Second))
			}
			if v, ok := opts.RawGetString("exclusive").(glua.LBool); ok {
				task.Exclusive = bool(v)
			}
			if v, ok := opts.RawGetString("max_queue").(glua.LNumber); ok {
				task.MaxServerQueue = int(v)
			}
			if v, ok := opts.RawGetString("wait_for").(glua.LString); ok && string(v) != "" {
				pat := string(v)
				if _, err := regexp.Compile(pat); err != nil {
					L.ArgError(2, fmt.Sprintf("invalid wait_for regex %q: %v", pat, err))
					return 0
				}
				task.WaitFor = pat
			}
		}
		id := rt.host.EnqueueTask(task)
		L.Push(glua.LNumber(id))
		return 1
	}))
	qTbl.RawSetString("add_chain", L.NewFunction(func(L *glua.LState) int {
		arr := L.CheckTable(1)
		n := arr.MaxN()
		tasks := make([]automation.Task, 0, n)
		for i := 1; i <= n; i++ {
			elem := arr.RawGetInt(i)
			task := automation.Task{
				Queue:    "any",
				Priority: automation.DefaultQueuePriority,
				Duration: 0,
				Tag:      "lua",
			}
			switch tv := elem.(type) {
			case glua.LString:
				task.Cmd = string(tv)
			case *glua.LTable:
				if v := tv.RawGetString("cmd"); v != glua.LNil {
					task.Cmd = v.String()
				}
				if v := tv.RawGetString("q"); v != glua.LNil {
					task.Queue = v.String()
				}
				if v, ok := tv.RawGetString("priority").(glua.LNumber); ok {
					task.Priority = int(v)
				}
				if v, ok := tv.RawGetString("dur").(glua.LNumber); ok {
					task.Duration = time.Duration(float64(v) * float64(time.Second))
				}
				if v, ok := tv.RawGetString("delay").(glua.LNumber); ok {
					task.Delay = time.Duration(float64(v) * float64(time.Second))
				}
				if v, ok := tv.RawGetString("timeout").(glua.LNumber); ok && v > 0 {
					task.Timeout = time.Duration(float64(v) * float64(time.Second))
				}
				if v, ok := tv.RawGetString("exclusive").(glua.LBool); ok {
					task.Exclusive = bool(v)
				}
				if v, ok := tv.RawGetString("max_queue").(glua.LNumber); ok {
					task.MaxServerQueue = int(v)
				}
				if v, ok := tv.RawGetString("wait_for").(glua.LString); ok && string(v) != "" {
					pat := string(v)
					if _, err := regexp.Compile(pat); err != nil {
						L.ArgError(1, fmt.Sprintf("invalid wait_for regex %q: %v", pat, err))
						return 0
					}
					task.WaitFor = pat
				}
			}
			if strings.TrimSpace(task.Cmd) != "" {
				tasks = append(tasks, task)
			}
		}
		ids := rt.host.EnqueueChain(tasks...)
		out := L.NewTable()
		for i, id := range ids {
			out.RawSetInt(i+1, glua.LNumber(id))
		}
		L.Push(out)
		return 1
	}))
	qTbl.RawSetString("flush", L.NewFunction(func(L *glua.LState) int {
		q := L.OptString(1, "")
		n := rt.host.FlushQueue(q)
		L.Push(glua.LNumber(n))
		return 1
	}))
	qTbl.RawSetString("remove", L.NewFunction(func(L *glua.LState) int {
		cmd := L.CheckString(1)
		n := rt.host.RemoveQueuedCmd(cmd)
		L.Push(glua.LNumber(n))
		return 1
	}))
	qTbl.RawSetString("size", L.NewFunction(func(L *glua.LState) int {
		qname := L.OptString(1, "")
		L.Push(glua.LNumber(rt.host.QueueLen(qname)))
		return 1
	}))
	L.SetGlobal("queue", qTbl)

	// clock() returns monotonic seconds since process start (safe replacement for os.clock).
	startMono := time.Now()
	L.SetGlobal("clock", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(time.Since(startMono).Seconds()))
		return 1
	}))

	// unix_time() returns wall-clock Unix seconds (safe read-only clock for persisted timers across restarts).
	L.SetGlobal("unix_time", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LNumber(float64(time.Now().UnixNano()) / 1e9))
		return 1
	}))

	// json module (encode/decode for storing structured Lua tables in SQLite KV state).
	jTbl := L.NewTable()
	jTbl.RawSetString("encode", L.NewFunction(func(L *glua.LState) int {
		v := L.CheckAny(1)
		b, err := json.Marshal(LuaToGo(v))
		if err != nil {
			L.RaiseError("json.encode: %v", err)
			return 0
		}
		L.Push(glua.LString(string(b)))
		return 1
	}))
	jTbl.RawSetString("decode", L.NewFunction(func(L *glua.LState) int {
		raw := L.CheckString(1)
		var out any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			L.Push(glua.LNil)
			L.Push(glua.LString(err.Error()))
			return 2
		}
		L.Push(GoToLua(L, out))
		return 1
	}))
	L.SetGlobal("json", jTbl)

	// state module (persistent KV backed by SQLite)
	sTbl := L.NewTable()
	sTbl.RawSetString("get", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val, ok, err := rt.host.GetKV(key)
		if err != nil || !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(glua.LString(val))
		return 1
	}))
	sTbl.RawSetString("set", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val := L.CheckString(2)
		if err := rt.host.SetKV(key, val); err != nil {
			L.RaiseError("state.set: %v", err)
			return 0
		}
		return 0
	}))
	charScope := func() string {
		name := strings.ToLower(strings.TrimSpace(rt.host.CharName()))
		if name == "" {
			return "session:" + rt.host.SessionName()
		}
		return "char:" + name
	}
	sTbl.RawSetString("char_get", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val, ok, err := rt.host.GetScopedKV(charScope(), key)
		if err != nil || !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(glua.LString(val))
		return 1
	}))
	sTbl.RawSetString("char_set", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val := L.CheckString(2)
		if err := rt.host.SetScopedKV(charScope(), key, val); err != nil {
			L.RaiseError("state.char_set: %v", err)
			return 0
		}
		return 0
	}))
	sTbl.RawSetString("global_get", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val, ok, err := rt.host.GetScopedKV("global", key)
		if err != nil || !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(glua.LString(val))
		return 1
	}))
	sTbl.RawSetString("global_set", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		val := L.CheckString(2)
		if err := rt.host.SetScopedKV("global", key, val); err != nil {
			L.RaiseError("state.global_set: %v", err)
			return 0
		}
		return 0
	}))
	L.SetGlobal("state", sTbl)

	// session table
	sesTbl := L.NewTable()
	sesTbl.RawSetString("name", glua.LString(rt.host.SessionName()))
	sesTbl.RawSetString("connected", L.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LBool(rt.host.IsConnected()))
		return 1
	}))
	sesTbl.RawSetString("gmcp", L.NewFunction(func(L *glua.LState) int {
		pkg := L.CheckString(1)
		v, ok := rt.host.GMCPValue(pkg)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(GoToLua(L, v))
		return 1
	}))
	sesTbl.RawSetString("send_gmcp", L.NewFunction(func(L *glua.LState) int {
		pkg := L.CheckString(1)
		var payload any
		if L.GetTop() >= 2 && L.Get(2) != glua.LNil {
			payload = LuaToGo(L.Get(2))
		}
		if err := rt.host.SendGMCP(pkg, payload); err != nil {
			L.Push(glua.LBool(false))
			L.Push(glua.LString(err.Error()))
			return 2
		}
		L.Push(glua.LBool(true))
		return 1
	}))
	sesTbl.RawSetString("items", L.NewFunction(func(L *glua.LState) int {
		loc := L.OptString(1, "worn")
		items := rt.host.GMCPItems(loc)
		L.Push(GoToLua(L, items))
		return 1
	}))
	sesTbl.RawSetString("msdp", L.NewFunction(func(L *glua.LState) int {
		key := L.CheckString(1)
		v, ok := rt.host.MSDPValue(key)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(GoToLua(L, v))
		return 1
	}))
	L.SetGlobal("session", sesTbl)

	// sessions table (cross-session coordination)
	allTbl := L.NewTable()
	allTbl.RawSetString("list", L.NewFunction(func(L *glua.LState) int {
		names := rt.host.ListSessions()
		t := L.NewTable()
		for i, n := range names {
			t.RawSetInt(i+1, glua.LString(n))
		}
		L.Push(t)
		return 1
	}))
	allTbl.RawSetString("send", L.NewFunction(func(L *glua.LState) int {
		target := L.CheckString(1)
		cmd := L.CheckString(2)
		if err := rt.host.SendToSession(target, cmd); err != nil {
			L.RaiseError("sessions.send: %v", err)
			return 0
		}
		return 0
	}))
	L.SetGlobal("sessions", allTbl)

	// atlas table (shared MUD-agnostic world graph & pathfinder)
	atlasTbl := L.NewTable()
	atlasTbl.RawSetString("room_count", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(glua.LNumber(0))
			return 1
		}
		L.Push(glua.LNumber(w.RoomCount()))
		return 1
	}))
	atlasTbl.RawSetString("room", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(glua.LNil)
			return 1
		}
		vnum := L.OptString(1, rt.host.CurrentRoomContext())
		if resolved, ok := w.ResolveDestination(vnum); ok {
			vnum = resolved
		}
		r, ok := w.GetRoom(vnum)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		tbl := L.NewTable()
		tbl.RawSetString("vnum", glua.LString(r.Vnum))
		tbl.RawSetString("name", glua.LString(r.Name))
		tbl.RawSetString("area", glua.LString(r.AreaName))
		tbl.RawSetString("terrain", glua.LString(r.Terrain))
		tbl.RawSetString("bank", glua.LBool(r.Bank))
		tbl.RawSetString("peaceful", glua.LBool(r.Peaceful))
		tbl.RawSetString("deathtrap", glua.LBool(r.Deathtrap))
		exTbl := L.NewTable()
		doorsTbl := L.NewTable()
		for dir, ex := range r.Exits {
			exTbl.RawSetString(dir, glua.LString(ex.ToVnum))
			if ex.Door != "" {
				doorsTbl.RawSetString(dir, glua.LString(ex.Door))
			}
		}
		tbl.RawSetString("exits", exTbl)
		tbl.RawSetString("doors", doorsTbl)
		L.Push(tbl)
		return 1
	}))
	atlasTbl.RawSetString("find_path", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(glua.LNil)
			return 1
		}
		destArg := L.CheckString(1)
		fromVnum := L.OptString(2, rt.host.CurrentRoomContext())
		destVnum, ok := w.ResolveDestination(destArg)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		path, found := w.FindPath(fromVnum, destVnum, atlas.PathOptions{CharLevel: rt.host.CharLevel()})
		if !found {
			L.Push(glua.LNil)
			return 1
		}
		tbl := L.NewTable()
		tbl.RawSetString("to", glua.LString(destVnum))
		tbl.RawSetString("steps", glua.LNumber(len(path.Steps)))
		tbl.RawSetString("cost", glua.LNumber(path.TotalCost))
		tbl.RawSetString("simplified", glua.LString(path.Simplified()))
		cmdsTbl := L.NewTable()
		for i, c := range path.Commands() {
			cmdsTbl.RawSetInt(i+1, glua.LString(c))
		}
		tbl.RawSetString("commands", cmdsTbl)
		L.Push(tbl)
		return 1
	}))
	atlasTbl.RawSetString("search", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(L.NewTable())
			return 1
		}
		q := L.CheckString(1)
		limit := L.OptInt(2, 20)
		rooms := w.SearchRooms(q, limit)
		out := L.NewTable()
		for i, r := range rooms {
			row := L.NewTable()
			row.RawSetString("vnum", glua.LString(r.Vnum))
			row.RawSetString("name", glua.LString(r.Name))
			row.RawSetString("area", glua.LString(r.AreaName))
			out.RawSetInt(i+1, row)
		}
		L.Push(out)
		return 1
	}))
	atlasTbl.RawSetString("set_exit", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(glua.LBool(false))
			return 1
		}
		fromVnum := L.CheckString(1)
		dir := L.CheckString(2)
		toVnum := L.CheckString(3)
		door := L.OptString(4, "")
		cmds := L.OptString(5, "")
		L.Push(glua.LBool(w.SetExit(fromVnum, dir, toVnum, door, cmds)))
		return 1
	}))
	atlasTbl.RawSetString("delete_exit", L.NewFunction(func(L *glua.LState) int {
		w := rt.host.World()
		if w == nil {
			L.Push(glua.LBool(false))
			return 1
		}
		fromVnum := L.CheckString(1)
		dir := L.CheckString(2)
		L.Push(glua.LBool(w.DeleteExit(fromVnum, dir)))
		return 1
	}))
	L.SetGlobal("atlas", atlasTbl)

	// mob.* — shared MUD-agnostic bestiary / mob registry (backed by SQLite mobs + mob_rooms)
	mobToLua := func(L *glua.LState, m bestiary.Mob) *glua.LTable {
		tbl := L.NewTable()
		tbl.RawSetString("key", glua.LString(m.Key))
		tbl.RawSetString("name", glua.LString(m.Name))
		tbl.RawSetString("mud", glua.LString(m.MUD))
		tbl.RawSetString("kills", glua.LNumber(m.Kills))
		tbl.RawSetString("deaths_to", glua.LNumber(m.DeathsTo))
		tbl.RawSetString("notes", glua.LString(m.Notes))
		tbl.RawSetString("first_seen", glua.LNumber(m.FirstSeen))
		tbl.RawSetString("last_seen", glua.LNumber(m.LastSeen))
		kwTbl := L.NewTable()
		for i, kw := range m.Keywords {
			kwTbl.RawSetInt(i+1, glua.LString(kw))
		}
		tbl.RawSetString("keywords", kwTbl)
		if len(m.Keywords) > 0 {
			tbl.RawSetString("keyword", glua.LString(m.Keywords[0]))
		}
		tagTbl := L.NewTable()
		for i, t := range m.Tags {
			tagTbl.RawSetInt(i+1, glua.LString(t))
		}
		tbl.RawSetString("tags", tagTbl)
		if len(m.Metadata) > 0 {
			tbl.RawSetString("meta", GoToLua(L, m.Metadata))
		} else {
			tbl.RawSetString("meta", L.NewTable())
		}
		roomsTbl := L.NewTable()
		for vnum, rs := range m.Rooms {
			rtbl := L.NewTable()
			rtbl.RawSetString("vnum", glua.LString(rs.RoomVnum))
			rtbl.RawSetString("area", glua.LString(rs.AreaName))
			rtbl.RawSetString("seen", glua.LNumber(rs.SeenCount))
			rtbl.RawSetString("last_seen", glua.LNumber(rs.LastSeen))
			if len(rs.Metadata) > 0 {
				rtbl.RawSetString("meta", GoToLua(L, rs.Metadata))
			} else {
				rtbl.RawSetString("meta", L.NewTable())
			}
			roomsTbl.RawSetString(vnum, rtbl)
		}
		tbl.RawSetString("rooms", roomsTbl)
		return tbl
	}

	currentAreaName := func() string {
		if v, ok := rt.host.GMCPValue("Room.Info"); ok {
			if m, ok := v.(map[string]any); ok {
				if area, ok := m["area"].(string); ok && strings.TrimSpace(area) != "" {
					return strings.TrimSpace(area)
				}
				if zone, ok := m["zone"].(string); ok && strings.TrimSpace(zone) != "" {
					return strings.TrimSpace(zone)
				}
			}
		}
		if w := rt.host.World(); w != nil {
			if r, ok := w.GetRoom(rt.host.CurrentRoomContext()); ok && r.AreaName != "" {
				return r.AreaName
			}
		}
		return ""
	}

	luaStringList := func(v glua.LValue) []string {
		switch tv := v.(type) {
		case glua.LString:
			if s := strings.TrimSpace(string(tv)); s != "" {
				return []string{s}
			}
		case *glua.LTable:
			var out []string
			n := tv.MaxN()
			for i := 1; i <= n; i++ {
				if elem := tv.RawGetInt(i); elem != glua.LNil {
					if s := strings.TrimSpace(elem.String()); s != "" {
						out = append(out, s)
					}
				}
			}
			return out
		}
		return nil
	}

	mobTbl := L.NewTable()
	mobTbl.RawSetString("count", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNumber(0))
			return 1
		}
		L.Push(glua.LNumber(b.Count()))
		return 1
	}))
	mobTbl.RawSetString("get", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		m, ok := b.Get(L.CheckString(1))
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(mobToLua(L, m))
		return 1
	}))
	mobTbl.RawSetString("keyword", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		kw := b.Keyword(L.CheckString(1))
		if kw == "" {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(glua.LString(kw))
		return 1
	}))
	mobTbl.RawSetString("set_keyword", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		m, ok := b.SetKeyword(L.CheckString(1), L.CheckString(2))
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(mobToLua(L, m))
		return 1
	}))
	mobTbl.RawSetString("tag", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		m, ok := b.Observe(bestiary.Observation{
			Name: L.CheckString(1),
			Tags: []string{L.CheckString(2)},
		})
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(mobToLua(L, m))
		return 1
	}))
	mobTbl.RawSetString("untag", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		m, ok := b.Observe(bestiary.Observation{
			Name:       L.CheckString(1),
			RemoveTags: []string{L.CheckString(2)},
		})
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(mobToLua(L, m))
		return 1
	}))
	mobTbl.RawSetString("observe", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LNil)
			return 1
		}
		obs := bestiary.Observation{
			Name: L.CheckString(1),
		}
		if opts, ok := L.Get(2).(*glua.LTable); ok {
			if kv := opts.RawGetString("key"); kv != glua.LNil {
				obs.Key = kv.String()
			}
			if rv := opts.RawGetString("room"); rv != glua.LNil {
				if rb, ok := rv.(glua.LBool); ok {
					if bool(rb) {
						obs.RoomVnum = rt.host.CurrentRoomContext()
					}
				} else {
					obs.RoomVnum = rv.String()
				}
			}
			if av := opts.RawGetString("area"); av != glua.LNil {
				obs.AreaName = av.String()
			} else if obs.RoomVnum != "" {
				obs.AreaName = currentAreaName()
			}
			if pkw := opts.RawGetString("keyword"); pkw != glua.LNil {
				obs.PrimaryKW = pkw.String()
			}
			obs.Keywords = append(obs.Keywords, luaStringList(opts.RawGetString("keywords"))...)
			obs.Tags = append(obs.Tags, luaStringList(opts.RawGetString("tag"))...)
			obs.Tags = append(obs.Tags, luaStringList(opts.RawGetString("tags"))...)
			obs.RemoveTags = append(obs.RemoveTags, luaStringList(opts.RawGetString("remove_tags"))...)
			if kv := opts.RawGetString("kill"); kv != glua.LNil {
				if kb, ok := kv.(glua.LBool); ok && bool(kb) {
					obs.KillDelta = 1
				} else if kn, ok := kv.(glua.LNumber); ok {
					obs.KillDelta = int64(kn)
				}
			}
			if dv := opts.RawGetString("death"); dv != glua.LNil {
				if db, ok := dv.(glua.LBool); ok && bool(db) {
					obs.DeathDelta = 1
				} else if dn, ok := dv.(glua.LNumber); ok {
					obs.DeathDelta = int64(dn)
				}
			}
			if sv := opts.RawGetString("seen"); sv != glua.LNil {
				if sn, ok := sv.(glua.LNumber); ok {
					obs.SeenDelta = int64(sn)
				}
			}
			if nv := opts.RawGetString("notes"); nv != glua.LNil {
				s := nv.String()
				obs.Notes = &s
			}
			if mv, ok := opts.RawGetString("meta").(*glua.LTable); ok {
				if goMap, ok := LuaToGo(mv).(map[string]any); ok {
					obs.Metadata = goMap
				}
			}
			if rmv, ok := opts.RawGetString("room_meta").(*glua.LTable); ok {
				if goMap, ok := LuaToGo(rmv).(map[string]any); ok {
					obs.RoomMeta = goMap
				}
			}
		}
		m, ok := b.Observe(obs)
		if !ok {
			L.Push(glua.LNil)
			return 1
		}
		L.Push(mobToLua(L, m))
		return 1
	}))
	mobTbl.RawSetString("in_room", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		out := L.NewTable()
		if b == nil {
			L.Push(out)
			return 1
		}
		vnum := L.OptString(1, rt.host.CurrentRoomContext())
		for i, m := range b.InRoom(vnum) {
			out.RawSetInt(i+1, mobToLua(L, m))
		}
		L.Push(out)
		return 1
	}))
	mobTbl.RawSetString("in_area", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		out := L.NewTable()
		if b == nil {
			L.Push(out)
			return 1
		}
		area := L.OptString(1, currentAreaName())
		limit := L.OptInt(2, 50)
		for i, m := range b.InArea(area, limit) {
			out.RawSetInt(i+1, mobToLua(L, m))
		}
		L.Push(out)
		return 1
	}))
	mobTbl.RawSetString("search", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		out := L.NewTable()
		if b == nil {
			L.Push(out)
			return 1
		}
		query := L.OptString(1, "")
		tag := ""
		limit := 30
		switch opt := L.Get(2).(type) {
		case glua.LNumber:
			limit = int(opt)
		case glua.LString:
			tag = string(opt)
		case *glua.LTable:
			if tv := opt.RawGetString("tag"); tv != glua.LNil {
				tag = tv.String()
			}
			if lv, ok := opt.RawGetString("limit").(glua.LNumber); ok {
				limit = int(lv)
			}
		}
		for i, m := range b.Search(query, tag, limit) {
			out.RawSetInt(i+1, mobToLua(L, m))
		}
		L.Push(out)
		return 1
	}))
	mobTbl.RawSetString("delete", L.NewFunction(func(L *glua.LState) int {
		b := rt.host.Bestiary()
		if b == nil {
			L.Push(glua.LBool(false))
			return 1
		}
		L.Push(glua.LBool(b.Delete(L.CheckString(1))))
		return 1
	}))
	L.SetGlobal("mob", mobTbl)

	// ui.* — custom sidebar panels rendered in both standalone and daemon/attach TUIs.
	uiTbl := L.NewTable()
	uiTbl.RawSetString("panel", L.NewFunction(func(L *glua.LState) int {
		id := strings.TrimSpace(L.CheckString(1))
		if id == "" {
			return 0
		}
		title := L.CheckString(2)
		var lines []string
		lv := L.Get(3)
		switch v := lv.(type) {
		case *glua.LTable:
			n := v.MaxN()
			for i := 1; i <= n; i++ {
				item := v.RawGetInt(i)
				if item != glua.LNil {
					lines = append(lines, item.String())
				}
			}
		case glua.LString:
			if s := string(v); s != "" {
				lines = strings.Split(s, "\n")
			}
		}
		side := "right"
		order := 50
		if opts, ok := L.Get(4).(*glua.LTable); ok {
			if sv := opts.RawGetString("side"); sv != glua.LNil {
				s := strings.ToLower(strings.TrimSpace(sv.String()))
				if s == "left" || s == "right" {
					side = s
				}
			}
			if ov := opts.RawGetString("order"); ov != glua.LNil {
				if n, ok := ov.(glua.LNumber); ok {
					order = int(n)
				}
			}
		}
		rt.host.SetCustomPanel(id, side, title, lines, order, rt.currentSource)
		return 0
	}))
	uiTbl.RawSetString("clear_panel", L.NewFunction(func(L *glua.LState) int {
		id := strings.TrimSpace(L.CheckString(1))
		if id != "" {
			rt.host.ClearCustomPanel(id)
		}
		return 0
	}))
	L.SetGlobal("ui", uiTbl)
}

// GoToLua recursively converts Go JSON/MSDP values into Lua values.
func GoToLua(L *glua.LState, v any) glua.LValue {
	switch tv := v.(type) {
	case nil:
		return glua.LNil
	case bool:
		return glua.LBool(tv)
	case string:
		return glua.LString(tv)
	case int:
		return glua.LNumber(tv)
	case int64:
		return glua.LNumber(tv)
	case float64:
		return glua.LNumber(tv)
	case []any:
		tbl := L.NewTable()
		for i, elem := range tv {
			tbl.RawSetInt(i+1, GoToLua(L, elem))
		}
		return tbl
	case map[string]any:
		tbl := L.NewTable()
		for k, val := range tv {
			tbl.RawSetString(k, GoToLua(L, val))
		}
		return tbl
	case []map[string]any:
		tbl := L.NewTable()
		for i, elem := range tv {
			tbl.RawSetInt(i+1, GoToLua(L, elem))
		}
		return tbl
	default:
		b, err := json.Marshal(tv)
		if err == nil {
			var decoded any
			if json.Unmarshal(b, &decoded) == nil {
				return GoToLua(L, decoded)
			}
		}
		return glua.LString(fmt.Sprint(tv))
	}
}

// LuaToGo recursively converts Lua values into Go JSON-marshalable values.
func LuaToGo(v glua.LValue) any {
	switch tv := v.(type) {
	case *glua.LNilType:
		return nil
	case glua.LBool:
		return bool(tv)
	case glua.LNumber:
		return float64(tv)
	case glua.LString:
		return string(tv)
	case *glua.LTable:
		maxN := tv.MaxN()
		isArray := maxN > 0
		count := 0
		tv.ForEach(func(k, _ glua.LValue) {
			count++
			if _, ok := k.(glua.LNumber); !ok {
				isArray = false
			}
		})
		if isArray && count == maxN {
			arr := make([]any, maxN)
			for i := 1; i <= maxN; i++ {
				arr[i-1] = LuaToGo(tv.RawGetInt(i))
			}
			return arr
		}
		obj := make(map[string]any, count)
		tv.ForEach(func(k, val glua.LValue) {
			obj[k.String()] = LuaToGo(val)
		})
		return obj
	default:
		return v.String()
	}
}

// FormatLValue renders a Lua value cleanly for REPL display.
func FormatLValue(v glua.LValue) string {
	switch tv := v.(type) {
	case *glua.LTable:
		var parts []string
		tv.ForEach(func(k, val glua.LValue) {
			parts = append(parts, fmt.Sprintf("%s=%s", k.String(), FormatLValue(val)))
		})
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return v.String()
	}
}
