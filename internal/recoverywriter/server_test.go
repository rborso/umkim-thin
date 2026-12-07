package recoverywriter

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rborso/umkim-thin/internal/recovery"
)

type fakeDir struct {
	account recovery.Account
	fail    bool
}

func (f *fakeDir) ByID(context.Context, string) (recovery.Account, error) {
	if f.fail {
		return recovery.Account{}, recovery.ErrIneligible
	}
	return f.account, nil
}
func (f *fakeDir) ByUsername(context.Context, string) (recovery.Account, error) {
	return f.account, nil
}
func (f *fakeDir) Authenticate(context.Context, string, string) (recovery.Account, error) {
	return f.account, nil
}

type fakeWriter struct {
	calls int
	last  string
}

func (f *fakeWriter) SetPassword(_ context.Context, username, _ string) error {
	f.calls++
	f.last = username
	return nil
}

func TestWriterConsumesTicketAndRechecksPolicy(t *testing.T) {
	dir := t.TempDir()
	store, err := recovery.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDir{account: recovery.Account{ID: "uuid-1", Username: "alice", Groups: []string{"recovery-users"}}}
	svc := &recovery.Service{Store: store, Directory: d, Policy: recovery.Policy{RecoveryGroup: "recovery-users"}}
	ctx := context.Background()
	token, err := svc.Enroll(ctx, "uuid-1", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Verify(ctx, "uuid-1", token); err != nil {
		t.Fatal(err)
	}
	_, reset, err := svc.Request(ctx, "alice", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	wr := &fakeWriter{}
	s := &Server{Socket: filepath.Join(dir, "writer.sock"), Service: svc, Writer: wr, Timeout: 5 * time.Second}
	go func() { _ = s.Serve(ctx) }()
	time.Sleep(200 * time.Millisecond)
	call := func(body string) response {
		conn, err := net.Dial("unix", s.Socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(body + "\n"))
		var r response
		_ = json.NewDecoder(conn).Decode(&r)
		return r
	}
	payload := `{"token":"` + reset + `","password":"NewPassword123"}`
	if r := call(payload); !r.OK || wr.calls != 1 || wr.last != "alice" {
		t.Fatalf("valid reset refused: %+v calls=%d", r, wr.calls)
	}
	if r := call(payload); r.OK || wr.calls != 1 {
		t.Fatalf("replayed ticket accepted: %+v calls=%d", r, wr.calls)
	}
	// Revoking eligibility after minting must refuse the write.
	_, reset2, err := svc.Request(ctx, "alice", "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	d.account.Groups = []string{"lldap_admin"}
	if r := call(`{"token":"` + reset2 + `","password":"NewPassword123"}`); r.OK || wr.calls != 1 {
		t.Fatalf("ineligible account reset: %+v calls=%d", r, wr.calls)
	}
	if r := call(`{"token":"` + strings.Repeat("a", 43) + `","password":"NewPassword123"}`); r.OK {
		t.Fatal("unknown token accepted")
	}
}
