// Package history is a small bounded, append-only JSONL store on the console
// volume. It keeps the audit trail and the finished-job history across a
// console restart without an external database: one active file plus a fixed
// number of rotated generations.
package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Store appends one JSON value per line. Rotation is by size: when the active
// file exceeds MaxBytes it becomes path.1, the older generations shift by one,
// and the oldest is removed. Reads visit the oldest file first so the caller can
// return a newest-last slice and trim from the end.
type Store struct {
	path     string
	maxBytes int64
	keep     int
	mu       sync.Mutex
}

// New returns a store rooted at path. keep is the number of files including
// the active one (minimum 2). A maxBytes <= 0 disables rotation (the active file
// is still bounded by the caller's own limits).
func New(path string, maxBytes int64, keep int) *Store {
	if keep < 2 {
		keep = 2
	}
	return &Store{path: path, maxBytes: maxBytes, keep: keep}
}

// Path is the active JSONL file.
func (s *Store) Path() string { return s.path }

func (s *Store) generation(i int) string {
	if i == 0 {
		return s.path
	}
	return fmt.Sprintf("%s.%d", s.path, i)
}

// Append writes v as one line, rotating first when the active file is already
// over its limit. The write is fsynced: losing the last audit line to a power
// cut defeats the purpose of persisting it.
func (s *Store) Append(v any) error {
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line := append(raw, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	if s.maxBytes > 0 {
		if info, err := os.Stat(s.path); err == nil && info.Size()+int64(len(line)) > s.maxBytes {
			if err := s.rotate(); err != nil {
				return err
			}
		}
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// rotate moves path -> path.1, path.1 -> path.2 ... and drops the oldest. The
// active file is closed by the time this runs (Append opens it only after).
func (s *Store) rotate() error {
	_ = os.Remove(s.generation(s.keep - 1))
	for i := s.keep - 2; i >= 1; i-- {
		if err := os.Rename(s.generation(i), s.generation(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(s.path, s.generation(1)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Tail returns up to limit values, oldest first. It tolerates a truncated or
// corrupt line (a crash mid-write): the line is skipped rather than failing the
// whole history.
func (s *Store) Tail(limit int) ([]json.RawMessage, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAllLocked()
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, nil
}

// ReadAll returns every retained value, oldest first.
func (s *Store) ReadAll() ([]json.RawMessage, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readAllLocked()
}

// Files lists the retained files, oldest first, for a support bundle.
func (s *Store) Files() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, s.keep)
	for i := s.keep - 1; i >= 0; i-- {
		if _, err := os.Stat(s.generation(i)); err == nil {
			out = append(out, s.generation(i))
		}
	}
	return out
}

func (s *Store) readAllLocked() ([]json.RawMessage, error) {
	var out []json.RawMessage
	for i := s.keep - 1; i >= 0; i-- {
		f, err := os.Open(s.generation(i))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if err := scanJSONLines(f, &out); err != nil {
			_ = f.Close()
			return nil, err
		}
		_ = f.Close()
	}
	return out, nil
}

func scanJSONLines(r io.Reader, out *[]json.RawMessage) error {
	sc := bufio.NewScanner(r)
	// One audit line or one job snapshot is small, but allow a large job result
	// (a release plan) without splitting it into corrupt fragments.
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			continue
		}
		*out = append(*out, json.RawMessage(line))
	}
	return sc.Err()
}

// Decode parses a JSONL value into v.
func Decode(raw json.RawMessage, v any) error {
	return json.Unmarshal(raw, v)
}
