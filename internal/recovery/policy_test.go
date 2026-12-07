package recovery

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

type fakeDirectory struct {
	account Account
	err     error
}

func (f *fakeDirectory) ByID(context.Context, string) (Account, error) {
	return f.account, f.err
}
func (f *fakeDirectory) ByUsername(context.Context, string) (Account, error) {
	return f.account, f.err
}
func (f *fakeDirectory) Authenticate(context.Context, string, string) (Account, error) {
	return f.account, f.err
}

func TestPolicyRejectsPrivilegedAndUnenrolled(t *testing.T) {
	p := Policy{RecoveryGroup: "recovery-users", AdminNames: []string{"operator"}, ServiceNames: []string{"svc-custom"}}
	for _, tc := range []struct {
		account Account
		allowed bool
	}{
		{Account{"uuid", "alice", []string{"recovery-users"}}, true},
		{Account{"uuid", "alice", nil}, false},
		{Account{"", "alice", []string{"recovery-users"}}, false},
		{Account{"uuid", "ADMIN", []string{"recovery-users"}}, false},
		{Account{"uuid", "operator", []string{"recovery-users"}}, false},
		{Account{"uuid", "svc-custom", []string{"recovery-users"}}, false},
		{Account{"uuid", "alice", []string{"recovery-users", "LLDAP_ADMIN"}}, false},
		{Account{"uuid", "alice", []string{"recovery-users", "lldap_password_manager"}}, false},
	} {
		if got := p.Eligible(tc.account); got != tc.allowed {
			t.Errorf("%+v: eligible = %v", tc.account, got)
		}
	}
	if (Policy{RecoveryGroup: "lldap_admin"}).Eligible(Account{"uuid", "alice", []string{"lldap_admin"}}) {
		t.Fatal("privileged group accepted as recovery group")
	}
}

func TestServiceRechecksPrivilegesAndIdentity(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := &fakeDirectory{account: Account{"uuid-1", "alice", []string{"recovery-users"}}}
	s := Service{Store: store, Directory: dir, Policy: Policy{RecoveryGroup: "recovery-users"}}
	ctx := context.Background()
	verify, err := s.Enroll(ctx, "uuid-1", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(ctx, "uuid-1", verify); err != nil {
		t.Fatal(err)
	}
	_, token, err := s.Request(ctx, "alice", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	dir.account.Groups = append(dir.account.Groups, "lldap_admin")
	if _, err := s.ConsumeAndAuthorize(ctx, token); !errors.Is(err, ErrIneligible) {
		t.Fatalf("promoted user: %v", err)
	}
	dir.account.Groups = []string{"recovery-users"}
	if _, err := s.ConsumeAndAuthorize(ctx, token); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("denied token reused: %v", err)
	}
	_, token, err = s.Request(ctx, "alice", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	dir.account.ID = "new-uuid"
	if _, err := s.ConsumeAndAuthorize(ctx, token); !errors.Is(err, ErrIneligible) {
		t.Fatalf("recreated user: %v", err)
	}
	dir.err = errors.New("directory unavailable")
	if _, _, err := s.Request(ctx, "alice", "alice@example.org"); !errors.Is(err, ErrIneligible) {
		t.Fatalf("directory outage: %v", err)
	}
}
