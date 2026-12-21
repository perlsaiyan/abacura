package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAsyncSQLiteFTS5AndKV(t *testing.T) {
	store, err := Open(":memory:", 1000)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	store.LogAsync(LogEntry{Session: "hero", Context: "3001", Raw: "A fierce dragon is dead!  R.I.P.", Stripped: "A fierce dragon is dead!  R.I.P."})
	store.LogAsync(LogEntry{Session: "hero", Context: "3001", Raw: "You receive 5000 experience points.", Stripped: "You receive 5000 experience points."})
	store.LogAsync(LogEntry{Session: "alt", Context: "3002", Raw: "A fierce goblin is dead!  R.I.P.", Stripped: "A fierce goblin is dead!  R.I.P."})
	store.Flush()

	results, err := store.SearchLogs(context.Background(), "hero", "dragon is dead!", 10)
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if len(results) != 1 || results[0].Session != "hero" {
		t.Fatalf("expected 1 FTS5 match for hero, got %#v", results)
	}

	if err := store.SetKV("session:hero", "kills", "42"); err != nil {
		t.Fatalf("SetKV: %v", err)
	}
	val, ok, err := store.GetKV("session:hero", "kills")
	if err != nil || !ok || val != "42" {
		t.Fatalf("GetKV = (%q, %v, %v), want (42, true, nil)", val, ok, err)
	}
}

func TestRotatingFileLogger(t *testing.T) {
	dir := t.TempDir()
	logger, err := NewRotatingFileLogger(dir, "testchar")
	if err != nil {
		t.Fatalf("NewRotatingFileLogger: %v", err)
	}
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	if err := logger.WriteLine(now, "\x1b[31mOuch!\x1b[0m", "Ouch!"); err != nil {
		t.Fatalf("WriteLine: %v", err)
	}
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "testchar-2026-12-21*.log"))
	if len(matches) != 2 {
		t.Fatalf("expected plain + ansi log files, got %v", matches)
	}
}
