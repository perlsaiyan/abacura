package storage

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// RotatingFileLogger writes both plaintext and raw ANSI logs to daily-rotated files per session.
type RotatingFileLogger struct {
	mu          sync.Mutex
	dir         string
	sessionName string
	currentDay  string
	plainFile   *os.File
	plainBuf    *bufio.Writer
	ansiFile    *os.File
	ansiBuf     *bufio.Writer
	closed      bool
}

// NewRotatingFileLogger opens per-session rotating log files in dir.
func NewRotatingFileLogger(dir, sessionName string) (*RotatingFileLogger, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir %s: %w", dir, err)
	}
	l := &RotatingFileLogger{
		dir:         dir,
		sessionName: sessionName,
	}
	if err := l.rotateLocked(time.Now()); err != nil {
		return nil, err
	}
	return l, nil
}

// WriteLine logs a single raw ANSI line and its stripped plaintext counterpart.
func (l *RotatingFileLogger) WriteLine(now time.Time, raw, stripped string) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}

	day := now.Format("2006-01-02")
	if day != l.currentDay {
		if err := l.rotateLocked(now); err != nil {
			return err
		}
	}

	ts := now.Format("15:04:05.000")
	if l.plainBuf != nil {
		_, _ = fmt.Fprintf(l.plainBuf, "%s %s\n", ts, stripped)
	}
	if l.ansiBuf != nil {
		_, _ = fmt.Fprintf(l.ansiBuf, "%s %s\n", ts, raw)
	}
	return nil
}

// Flush flushes buffered log output to disk.
func (l *RotatingFileLogger) Flush() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.plainBuf != nil {
		_ = l.plainBuf.Flush()
	}
	if l.ansiBuf != nil {
		_ = l.ansiBuf.Flush()
	}
}

// Close flushes and closes both log files.
func (l *RotatingFileLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	return l.closeFilesLocked()
}

func (l *RotatingFileLogger) rotateLocked(now time.Time) error {
	_ = l.closeFilesLocked()
	day := now.Format("2006-01-02")

	plainPath := filepath.Join(l.dir, fmt.Sprintf("%s-%s.log", l.sessionName, day))
	ansiPath := filepath.Join(l.dir, fmt.Sprintf("%s-%s.ansi.log", l.sessionName, day))

	pf, err := os.OpenFile(plainPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	af, err := os.OpenFile(ansiPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		_ = pf.Close()
		return err
	}

	l.currentDay = day
	l.plainFile = pf
	l.plainBuf = bufio.NewWriterSize(pf, 16*1024)
	l.ansiFile = af
	l.ansiBuf = bufio.NewWriterSize(af, 16*1024)
	return nil
}

func (l *RotatingFileLogger) closeFilesLocked() error {
	var firstErr error
	if l.plainBuf != nil {
		_ = l.plainBuf.Flush()
		l.plainBuf = nil
	}
	if l.plainFile != nil {
		if err := l.plainFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		l.plainFile = nil
	}
	if l.ansiBuf != nil {
		_ = l.ansiBuf.Flush()
		l.ansiBuf = nil
	}
	if l.ansiFile != nil {
		if err := l.ansiFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		l.ansiFile = nil
	}
	return firstErr
}
