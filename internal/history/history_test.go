package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRotatesAndKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	// maxBytes=1 forces a rotation on every append, so the newest keep-1 lines
	// are deterministic.
	s := New(path, 1, 3)
	for i := 0; i < 10; i++ {
		if err := s.Append(map[string]int{"n": i}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	all, err := s.ReadAll()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// Three files retain at most three records (active + two generations).
	if len(all) != 3 {
		t.Fatalf("retained = %d, want 3", len(all))
	}
	var last map[string]int
	if err := json.Unmarshal(all[len(all)-1], &last); err != nil {
		t.Fatal(err)
	}
	if last["n"] != 9 {
		t.Fatalf("newest = %v, want n=9", last)
	}
	tail, err := s.Tail(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail) != 2 {
		t.Fatalf("tail = %d, want 2", len(tail))
	}
}

func TestStoreSkipsCorruptLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(path, []byte("{\"n\":1}\nnot json\n{\"n\":2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(path, 0, 3)
	all, err := s.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("valid lines = %d, want 2 (corrupt line skipped)", len(all))
	}
}

func TestStoreWithoutRotationAppends(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "jobs.jsonl"), 0, 2)
	for i := 0; i < 5; i++ {
		if err := s.Append(i); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(s.Files()); got != 1 {
		t.Fatalf("files = %d, want 1 (rotation disabled)", got)
	}
}
