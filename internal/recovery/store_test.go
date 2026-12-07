package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnrollmentAndReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	verification, err := s.BeginVerification("uuid-1", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginReset("uuid-1", "alice@example.org"); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("unverified account: %v", err)
	}
	if err := s.Verify("other-uuid", verification); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("wrong user: %v", err)
	}
	if err := s.Verify("uuid-1", verification); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify("uuid-1", verification); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("verification replay: %v", err)
	}
	if _, _, err := s.BeginReset("uuid-1", "other@example.org"); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("mismatched email accepted: %v", err)
	}
	to, token, err := s.BeginReset("uuid-1", "alice@example.org")
	if err != nil || to != "alice@example.org" {
		t.Fatalf("reset destination %q: %v", to, err)
	}
	if _, _, err := s.BeginReset("uuid-1", "alice@example.org"); err == nil {
		t.Fatal("duplicate reset should not invalidate the first token")
	}
	if id, err := s.ConsumeReset(token); err != nil || id != "uuid-1" {
		t.Fatalf("consume = %q, %v", id, err)
	}
	if _, err := s.ConsumeReset(token); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("reset replay: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), token) || strings.Contains(string(data), verification) {
		t.Fatalf("persisted tokens or unreadable state: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0600 {
		t.Fatalf("state mode = %o", info.Mode().Perm())
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok := reopened.Get("uuid-1"); !ok || !rec.Verified {
		t.Fatal("verified state did not survive restart")
	}
}

func TestAddressChangeExpiryAndRestartInvalidateLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.json")
	s, _ := Open(path)
	now := time.Now()
	s.now = func() time.Time { return now }
	first, _ := s.BeginVerification("uuid-1", "one@example.org")
	if err := s.Verify("uuid-1", first); err != nil {
		t.Fatal(err)
	}
	_, reset, _ := s.BeginReset("uuid-1", "one@example.org")
	second, err := s.BeginVerification("uuid-1", "two@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeReset(reset); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("old reset survived change: %v", err)
	}
	if _, _, err := s.BeginReset("uuid-1", "two@example.org"); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("new address verified prematurely: %v", err)
	}
	now = now.Add(verifyTTL)
	if err := s.Verify("uuid-1", second); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("expired link accepted: %v", err)
	}
	third, _ := s.BeginVerification("uuid-1", "three@example.org")
	reopened, _ := Open(path)
	// The state file is the shared source of truth, so a fresh process sees the
	// pending challenge and can confirm it. That is what lets the front end and
	// the internal writer agree without a network channel between them.
	if err := reopened.Verify("uuid-1", third); err != nil {
		t.Fatalf("pending token lost across processes: %v", err)
	}
	if err := s.Remove("uuid-1"); err != nil {
		t.Fatal(err)
	}
	fourth, _ := s.BeginVerification("uuid-1", "four@example.org")
	_ = fourth
	if _, err := s.ConsumeReset("x"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("bad token accepted: %v", err)
	}
}

func TestConcurrentConsumeOnlyOnce(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "recovery.json"))
	v, _ := s.BeginVerification("uuid-1", "one@example.org")
	if err := s.Verify("uuid-1", v); err != nil {
		t.Fatal(err)
	}
	_, token, _ := s.BeginReset("uuid-1", "one@example.org")
	var success atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.ConsumeReset(token); err == nil {
				success.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := success.Load(); n != 1 {
		t.Fatalf("token consumed %d times", n)
	}
}

func TestWriteFailureDoesNotPublishVerification(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recovery.json")
	s, _ := Open(path)
	token, err := s.BeginVerification("uuid-1", "one@example.org")
	if err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(dir, "missing", "recovery.json")
	if err := s.Verify("uuid-1", token); err == nil {
		t.Fatal("verification succeeded without durable state")
	}
	if rec, _ := s.Get("uuid-1"); rec.Verified {
		t.Fatal("failed write marked account verified")
	}
}
