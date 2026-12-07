// Package recovery contains the state machine for verified recovery addresses.
//
// The state file is the single source of truth and is safe to share between the
// public front end and the internal password writer: every operation takes an
// exclusive file lock and reloads first. Only SHA-256 digests of challenge
// tokens are stored, never the tokens themselves.
package recovery

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rborso/umkim-thin/internal/accountmail"
)

var ErrInvalidChallenge = errors.New("invalid or expired challenge")
var ErrNotVerified = errors.New("no verified recovery address")

const (
	verifyTTL = 24 * time.Hour
	resetTTL  = 20 * time.Minute
)

type Record struct {
	Address    string    `json:"address"`
	Verified   bool      `json:"verified"`
	Generation uint64    `json:"generation"`
	Updated    time.Time `json:"updated"`
}

type challenge struct {
	Account    string    `json:"account"`
	Generation uint64    `json:"generation"`
	Expires    time.Time `json:"expires"`
	Purpose    string    `json:"purpose"`
}

type state struct {
	Version    int                  `json:"version"`
	Records    map[string]Record    `json:"records"`
	Challenges map[string]challenge `json:"challenges"`
}

// Store shares one directory with other processes. It keeps no long-lived
// in-memory copy: every call locks, reloads and writes atomically.
type Store struct {
	path string
	now  func() time.Time
}

func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// Validate an existing file so a corrupt state fails loudly at startup.
	if _, err := s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) lock() (*os.File, error) {
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func (s *Store) read() (state, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return state{Version: 1, Records: map[string]Record{}, Challenges: map[string]challenge{}}, nil
	}
	if err != nil {
		return state{}, err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil || st.Version != 1 {
		return state{}, errors.New("invalid recovery state")
	}
	if st.Records == nil {
		st.Records = map[string]Record{}
	}
	if st.Challenges == nil {
		st.Challenges = map[string]challenge{}
	}
	for account, record := range st.Records {
		if account == "" || record.Generation == 0 || !accountmail.ValidMailbox(record.Address) {
			return state{}, errors.New("invalid recovery record")
		}
	}
	return st, nil
}

func (s *Store) write(st state) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".recovery-*")
	if err != nil {
		return fmt.Errorf("writing recovery state: %w", err)
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("writing recovery state: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("writing recovery state: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("writing recovery state: %w", err)
	}
	if err := os.Chmod(f.Name(), 0600); err != nil {
		return fmt.Errorf("writing recovery state: %w", err)
	}
	return os.Rename(f.Name(), s.path)
}

// mutate runs fn under the exclusive lock with freshly loaded state, then
// persists only when fn reports a change.
func (s *Store) mutate(fn func(*state) (bool, error)) error {
	l, err := s.lock()
	if err != nil {
		return fmt.Errorf("locking recovery state: %w", err)
	}
	defer unlock(l)
	st, err := s.read()
	if err != nil {
		return err
	}
	changed, err := fn(&st)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return s.write(st)
}

func (s *Store) view(fn func(*state) error) error {
	l, err := s.lock()
	if err != nil {
		return fmt.Errorf("locking recovery state: %w", err)
	}
	defer unlock(l)
	st, err := s.read()
	if err != nil {
		return err
	}
	return fn(&st)
}

func (s *Store) Get(account string) (Record, bool) {
	var out Record
	var ok bool
	_ = s.view(func(st *state) error {
		out, ok = st.Records[account]
		return nil
	})
	return out, ok
}

func (s *Store) BeginVerification(account, address string) (string, error) {
	if account == "" || !accountmail.ValidMailbox(address) {
		return "", errors.New("invalid recovery account or address")
	}
	token, raw, err := newToken()
	if err != nil {
		return "", err
	}
	err = s.mutate(func(st *state) (bool, error) {
		old := st.Records[account]
		if old.Generation == ^uint64(0) {
			return false, errors.New("recovery generation exhausted")
		}
		st.Records[account] = Record{Address: address, Generation: old.Generation + 1, Updated: s.now().UTC()}
		// A new address invalidates every outstanding challenge for this account.
		for digest, c := range st.Challenges {
			if c.Account == account {
				delete(st.Challenges, digest)
			}
		}
		st.Challenges[digestOf(raw)] = challenge{
			Account: account, Generation: old.Generation + 1, Expires: s.now().Add(verifyTTL), Purpose: "verify",
		}
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) Verify(account, token string) error {
	_, err := s.VerifyByToken(token, account)
	return err
}

// VerifyByToken confirms a link that carries only its token. The bound account
// comes from the stored challenge. requireAccount, when set, must match.
func (s *Store) VerifyByToken(token, requireAccount string) (string, error) {
	var account string
	err := s.mutate(func(st *state) (bool, error) {
		digest, c, ok := lookup(st, token, "verify", s.now())
		if !ok || (requireAccount != "" && c.Account != requireAccount) {
			return false, ErrInvalidChallenge
		}
		r := st.Records[c.Account]
		r.Verified, r.Updated = true, s.now().UTC()
		st.Records[c.Account] = r
		delete(st.Challenges, digest)
		account = c.Account
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return account, nil
}

func (s *Store) BeginReset(account, email string) (string, string, error) {
	if account == "" || email == "" {
		return "", "", ErrNotVerified
	}
	token, raw, err := newToken()
	if err != nil {
		return "", "", err
	}
	var address string
	err = s.mutate(func(st *state) (bool, error) {
		r, ok := st.Records[account]
		if !ok || !r.Verified || !strings.EqualFold(r.Address, email) {
			return false, ErrNotVerified
		}
		now := s.now()
		prune(st, now)
		for _, c := range st.Challenges {
			if c.Account == account && c.Purpose == "reset" {
				return false, errors.New("a reset is already pending")
			}
		}
		st.Challenges[digestOf(raw)] = challenge{Account: account, Generation: r.Generation, Expires: now.Add(resetTTL), Purpose: "reset"}
		address = r.Address
		return true, nil
	})
	if err != nil {
		return "", "", err
	}
	return address, token, nil
}

// ConsumeReset removes the ticket before the caller attempts the directory
// write, so a failure can never be retried with the same link.
func (s *Store) ConsumeReset(token string) (string, error) {
	var account string
	err := s.mutate(func(st *state) (bool, error) {
		digest, c, ok := lookup(st, token, "reset", s.now())
		if !ok {
			return false, ErrInvalidChallenge
		}
		r, exists := st.Records[c.Account]
		if !exists || !r.Verified || r.Generation != c.Generation {
			delete(st.Challenges, digest)
			return true, ErrInvalidChallenge
		}
		delete(st.Challenges, digest)
		account = c.Account
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return account, nil
}

func (s *Store) Remove(account string) error {
	if account == "" {
		return errors.New("account is required")
	}
	return s.mutate(func(st *state) (bool, error) {
		delete(st.Records, account)
		for digest, c := range st.Challenges {
			if c.Account == account {
				delete(st.Challenges, digest)
			}
		}
		return true, nil
	})
}

func lookup(st *state, token, purpose string, now time.Time) (string, challenge, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return "", challenge{}, false
	}
	digest := digestOf(raw)
	c, ok := st.Challenges[digest]
	if !ok || c.Purpose != purpose || !now.Before(c.Expires) {
		return "", challenge{}, false
	}
	r, exists := st.Records[c.Account]
	if !exists || r.Generation != c.Generation || (purpose == "reset" && !r.Verified) {
		return "", challenge{}, false
	}
	return digest, c, true
}

func prune(st *state, now time.Time) {
	for digest, c := range st.Challenges {
		if !now.Before(c.Expires) {
			delete(st.Challenges, digest)
		}
	}
}

func digestOf(raw []byte) string {
	d := sha256.Sum256(raw)
	return hex.EncodeToString(d[:])
}

func newToken() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	return base64.RawURLEncoding.EncodeToString(raw), raw, nil
}
