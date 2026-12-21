package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// LogEntry represents a single MUD/client log line stored in SQLite + FTS5.
type LogEntry struct {
	ID       int64
	Session  string
	Timestamp time.Time
	Context  string // e.g., current room vnum or tag
	Raw      string
	Stripped string
}

// Store manages the unified SQLite database with a single async batched writer goroutine.
type Store struct {
	db       *sql.DB
	ringSize int

	writeCh chan LogEntry
	flushCh chan chan struct{}
	stopCh  chan struct{}
	wg      sync.WaitGroup
	closed  bool
	mu      sync.Mutex
}

// Open opens (or creates) the unified Abacura SQLite database in WAL mode with FTS5.
// Pass ":memory:" for an ephemeral in-memory database (great for tests).
func Open(path string, ringSize int) (*Store, error) {
	if ringSize <= 0 {
		ringSize = 100000
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	dsn := path
	if path != ":memory:" {
		dsn = path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Single connection keeps :memory: consistent and prevents SQLITE_BUSY under modernc.
	db.SetMaxOpenConns(1)

	if err := initSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	s := &Store{
		db:       db,
		ringSize: ringSize,
		writeCh:  make(chan LogEntry, 4096),
		flushCh:  make(chan chan struct{}),
		stopCh:   make(chan struct{}),
	}

	s.wg.Add(1)
	go s.writerLoop()

	return s, nil
}

func initSchema(db *sql.DB) error {
	stmts := []string{
		`PRAGMA foreign_keys = ON;`,
		`CREATE TABLE IF NOT EXISTS logs (
			id       INTEGER PRIMARY KEY AUTOINCREMENT,
			session  TEXT NOT NULL,
			ts_ns    INTEGER NOT NULL,
			context  TEXT NOT NULL DEFAULT '',
			raw      TEXT NOT NULL,
			stripped TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_logs_session_ts ON logs(session, ts_ns DESC);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS logs_fts USING fts5(
			stripped,
			session UNINDEXED,
			context UNINDEXED,
			content='logs',
			content_rowid='id'
		);`,
		`CREATE TRIGGER IF NOT EXISTS logs_ai AFTER INSERT ON logs BEGIN
			INSERT INTO logs_fts(rowid, stripped, session, context) VALUES (new.id, new.stripped, new.session, new.context);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS logs_ad AFTER DELETE ON logs BEGIN
			INSERT INTO logs_fts(logs_fts, rowid, stripped, session, context) VALUES ('delete', old.id, old.stripped, old.session, old.context);
		END;`,
		`CREATE TABLE IF NOT EXISTS kv_state (
			scope      TEXT NOT NULL,
			key        TEXT NOT NULL,
			value      TEXT NOT NULL,
			updated_ns INTEGER NOT NULL,
			PRIMARY KEY (scope, key)
		);`,
		`CREATE TABLE IF NOT EXISTS rooms (
			mud          TEXT NOT NULL DEFAULT 'kallisti',
			vnum         TEXT NOT NULL,
			area_name    TEXT NOT NULL DEFAULT '',
			name         TEXT NOT NULL DEFAULT '',
			terrain      TEXT NOT NULL DEFAULT '',
			metadata_json TEXT NOT NULL DEFAULT '{}',
			last_visited INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (mud, vnum)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_rooms_area ON rooms(mud, area_name);`,
		`CREATE TABLE IF NOT EXISTS exits (
			mud          TEXT NOT NULL DEFAULT 'kallisti',
			from_vnum    TEXT NOT NULL,
			direction    TEXT NOT NULL,
			to_vnum      TEXT NOT NULL DEFAULT '',
			door         TEXT NOT NULL DEFAULT '',
			commands     TEXT NOT NULL DEFAULT '',
			weight       REAL NOT NULL DEFAULT 1.0,
			metadata_json TEXT NOT NULL DEFAULT '{}',
			PRIMARY KEY (mud, from_vnum, direction),
			FOREIGN KEY (mud, from_vnum) REFERENCES rooms(mud, vnum) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_exits_to ON exits(mud, to_vnum);`,
		`CREATE TABLE IF NOT EXISTS locations (
			mud      TEXT NOT NULL DEFAULT 'kallisti',
			category TEXT NOT NULL,
			name     TEXT NOT NULL,
			vnum     TEXT NOT NULL,
			notes    TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (mud, category, name)
		);`,
		`CREATE TABLE IF NOT EXISTS ai_audit (
			id        INTEGER PRIMARY KEY AUTOINCREMENT,
			ts_ns     INTEGER NOT NULL,
			session   TEXT NOT NULL,
			actor     TEXT NOT NULL,
			action    TEXT NOT NULL,
			payload   TEXT NOT NULL,
			status    TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ai_audit_session_ts ON ai_audit(session, ts_ns DESC);`,
	}

	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("init schema failed on %q: %w", stmt[:min(48, len(stmt))], err)
		}
	}
	return nil
}

// DB exposes the underlying *sql.DB for Phase 2 atlas/migration queries.
func (s *Store) DB() *sql.DB {
	return s.db
}

// LogAsync enqueues a log entry for batched background persistence.
// Never blocks the UI or socket loop; drops oldest/newest safely only if channel completely fills.
func (s *Store) LogAsync(entry LogEntry) {
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	select {
	case s.writeCh <- entry:
	default:
		// Channel saturated under extreme burst; drop to protect UI latency.
	}
}

// Flush blocks until all previously queued async log entries have been committed.
func (s *Store) Flush() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	done := make(chan struct{})
	select {
	case s.flushCh <- done:
		<-done
	case <-s.stopCh:
	}
}

// Close flushes all pending batched writes and closes SQLite cleanly.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopCh)
	s.mu.Unlock()

	s.wg.Wait()
	return s.db.Close()
}

func (s *Store) writerLoop() {
	defer s.wg.Done()

	const maxBatch = 128
	batch := make([]LogEntry, 0, maxBatch)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	var totalInserted int

	commitBatch := func() {
		if len(batch) == 0 {
			return
		}
		tx, err := s.db.Begin()
		if err != nil {
			batch = batch[:0]
			return
		}
		stmt, err := tx.Prepare(`INSERT INTO logs(session, ts_ns, context, raw, stripped) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			_ = tx.Rollback()
			batch = batch[:0]
			return
		}
		for _, e := range batch {
			_, _ = stmt.Exec(e.Session, e.Timestamp.UnixNano(), e.Context, e.Raw, e.Stripped)
		}
		_ = stmt.Close()
		_ = tx.Commit()

		totalInserted += len(batch)
		batch = batch[:0]

		// Periodically prune old rows beyond ringSize so DB stays bounded.
		if s.ringSize > 0 && totalInserted >= 1000 {
			totalInserted = 0
			_, _ = s.db.Exec(`DELETE FROM logs WHERE id <= (SELECT MAX(id) - ? FROM logs)`, s.ringSize)
		}
	}

	drainAndCommit := func() {
		for {
			select {
			case e := <-s.writeCh:
				batch = append(batch, e)
				if len(batch) >= maxBatch {
					commitBatch()
				}
			default:
				commitBatch()
				return
			}
		}
	}

	for {
		select {
		case e := <-s.writeCh:
			batch = append(batch, e)
			if len(batch) >= maxBatch {
				commitBatch()
			}
		case <-ticker.C:
			commitBatch()
		case done := <-s.flushCh:
			drainAndCommit()
			close(done)
		case <-s.stopCh:
			drainAndCommit()
			return
		}
	}
}

// SearchLogs queries the FTS5 index for matching lines in a session (or all sessions if session == "").
func (s *Store) SearchLogs(ctx context.Context, session, query string, limit int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return s.RecentLogs(ctx, session, limit)
	}

	// Quote user query safely as an FTS5 phrase if it contains special operators.
	ftsQuery := sanitizeFTSQuery(query)

	var rows *sql.Rows
	var err error
	if session != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT l.id, l.session, l.ts_ns, l.context, l.raw, l.stripped
			FROM logs_fts f
			JOIN logs l ON l.id = f.rowid
			WHERE logs_fts MATCH ? AND l.session = ?
			ORDER BY l.ts_ns DESC
			LIMIT ?
		`, ftsQuery, session, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT l.id, l.session, l.ts_ns, l.context, l.raw, l.stripped
			FROM logs_fts f
			JOIN logs l ON l.id = f.rowid
			WHERE logs_fts MATCH ?
			ORDER BY l.ts_ns DESC
			LIMIT ?
		`, ftsQuery, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("search logs %q: %w", query, err)
	}
	defer rows.Close()

	return scanLogRows(rows)
}

// RecentLogs returns the most recent `limit` lines in chronological order.
func (s *Store) RecentLogs(ctx context.Context, session string, limit int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows *sql.Rows
	var err error
	if session != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, session, ts_ns, context, raw, stripped
			FROM logs
			WHERE session = ?
			ORDER BY id DESC
			LIMIT ?
		`, session, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, session, ts_ns, context, raw, stripped
			FROM logs
			ORDER BY id DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanLogRows(rows)
}

func scanLogRows(rows *sql.Rows) ([]LogEntry, error) {
	var desc []LogEntry
	for rows.Next() {
		var e LogEntry
		var tsNS int64
		if err := rows.Scan(&e.ID, &e.Session, &tsNS, &e.Context, &e.Raw, &e.Stripped); err != nil {
			return nil, err
		}
		e.Timestamp = time.Unix(0, tsNS)
		desc = append(desc, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse to chronological order.
	for i, j := 0, len(desc)-1; i < j; i, j = i+1, j-1 {
		desc[i], desc[j] = desc[j], desc[i]
	}
	return desc, nil
}

func sanitizeFTSQuery(q string) string {
	// Wrap as escaped phrase so punctuation like ".", "!", "-" never causes FTS5 syntax errors.
	escaped := strings.ReplaceAll(q, `"`, `""`)
	return `"` + escaped + `"`
}

// SetKV stores a persistent string value in kv_state (used by Lua scripts and settings).
func (s *Store) SetKV(scope, key, value string) error {
	_, err := s.db.Exec(`
		INSERT INTO kv_state(scope, key, value, updated_ns) VALUES (?, ?, ?, ?)
		ON CONFLICT(scope, key) DO UPDATE SET value=excluded.value, updated_ns=excluded.updated_ns
	`, scope, key, value, time.Now().UnixNano())
	return err
}

// GetKV retrieves a persistent value from kv_state.
func (s *Store) GetKV(scope, key string) (string, bool, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM kv_state WHERE scope = ? AND key = ?`, scope, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}
