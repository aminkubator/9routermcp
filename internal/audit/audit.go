// Package audit writes an append-only JSON-lines log of every changing action
// (combos, models, providers, settings, updates), including dry
// runs and refusals. Secrets are never logged.
package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Entry is one audit record.
type Entry struct {
	Time    time.Time `json:"time"`
	Tool    string    `json:"tool"`
	Params  any       `json:"params,omitempty"`
	DryRun  bool      `json:"dry_run,omitempty"`
	OK      bool      `json:"ok"`
	Message string    `json:"message,omitempty"`
}

// Logger appends entries to a file. A nil *Logger discards everything.
type Logger struct {
	mu sync.Mutex
	f  *os.File
}

// Open opens (creating if needed) an append-only audit file with mode 0600.
func Open(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	return &Logger{f: f}, nil
}

// Log writes one entry. Callers refuse to act when it fails.
func (l *Logger) Log(e Entry) error {
	if l == nil {
		return nil
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.f.Write(append(b, '\n'))
	return err
}

// Close closes the file.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	return l.f.Close()
}

// Tail returns the last n entries of the audit file at path, newest first.
// A missing file has no entries; unreadable lines are skipped.
// shortcut: scans the whole file per call; rotate the log if it grows to many MB.
func Tail(path string, n int) ([]Entry, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 4<<20) // combo params can be long
	for sc.Scan() {
		lines = append(lines, slices.Clone(sc.Bytes())) // Bytes is reused by the next Scan
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		var e Entry
		if json.Unmarshal(lines[i], &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
