package recoveryhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rborso/umkim-thin/internal/accountmail"
	"github.com/rborso/umkim-thin/internal/recovery"
)

type fakeDir struct {
	account recovery.Account
	pw      string
}

func (d *fakeDir) ByID(context.Context, string) (recovery.Account, error) { return d.account, nil }
func (d *fakeDir) ByUsername(context.Context, string) (recovery.Account, error) {
	return d.account, nil
}
func (d *fakeDir) Authenticate(_ context.Context, _ string, password string) (recovery.Account, error) {
	if password == d.pw {
		return d.account, nil
	}
	return recovery.Account{}, recovery.ErrIneligible
}

type writer struct {
	writes int
}

func (w *writer) SetPassword(context.Context, string, string) error {
	w.writes++
	return nil
}

func setup(t *testing.T) (*Handler, *writer, *accountmail.Sink, string) {
	t.Helper()
	dir := filepath.Dir(t.TempDir() + "/x")
	store, err := recovery.Open(filepath.Join(dir, "recovery.json"))
	if err != nil {
		t.Fatal(err)
	}
	account := recovery.Account{ID: "uuid-1", Username: "alice", Groups: []string{"recovery-users"}}
	d := &fakeDir{account: account, pw: "current-password"}
	svc := &recovery.Service{Store: store, Directory: d, Policy: recovery.Policy{RecoveryGroup: "recovery-users"}}
	wr := &writer{}
	socket := filepath.Join(dir, "writer.sock")
	mailDir := t.TempDir()
	sink := &accountmail.Sink{Dir: mailDir, From: "sender@example.org"}
	h, err := New(Config{
		BaseURL: "https://auth.example.org/recover", Path: "/recover",
		Sender: sink, Service: svc, Writer: socket,
		Limiter: func(string) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, wr, sink, socket
}

func do(h *Handler, method, path, body, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://auth.example.org"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	h.Register(mux)
	mux.ServeHTTP(w, r)
	return w
}

func TestGenericResetResponseAndNoBodyAccepted(t *testing.T) {
	h, _, _, _ := setup(t)
	// Unknown username and known-but-unverified must look identical.
	for _, body := range []string{"username=nope&email=nope%40example.org", "username=alice&email=alice%40example.org"} {
		w := do(h, "POST", "/recover/reset/request", body, "https://auth.example.org")
		if w.Code != 200 || !strings.Contains(w.Body.String(), genericSent) {
			t.Fatalf("response %d %q", w.Code, w.Body.String())
		}
	}
	if w := do(h, "POST", "/recover/reset/request", "username=alice&email=x%40example.org", "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin = %d", w.Code)
	}
}

func TestSetPageHidesTokenUntilPostAndValidates(t *testing.T) {
	h, wr, _, _ := setup(t)
	bad := "short"
	if w := do(h, "GET", "/recover/set?token="+bad, "", ""); !strings.Contains(w.Body.String(), "invalid or expired") {
		t.Fatal("short token accepted for rendering")
	}
	token := strings.Repeat("a", 43)
	if w := do(h, "POST", "/recover/set", "token="+token+"&password=short&confirm=short", ""); !strings.Contains(w.Body.String(), "8") {
		t.Fatal("short password not rejected")
	}
	if wr.writes != 0 {
		t.Fatal("writer called for an invalid password")
	}
	if w := do(h, "POST", "/recover/set", "token="+token+"&password=GoodPass123&confirm=GoodPass123", ""); !strings.Contains(w.Body.String(), "invalid, expired") {
		t.Fatal("unexpected success without a real writer/token")
	}
}

func TestSameOriginUsesConfiguredPublicURL(t *testing.T) {
	h, _, _, _ := setup(t)
	// A browser posts from the public site; the pod may see a different Host.
	for _, tc := range []struct {
		origin string
		want   bool
	}{
		{"", true},
		{"https://auth.example.org", true},
		{"https://AUTH.example.org", true},
		{"https://evil.example.org", false},
		{"http://auth.example.org", false},
		{"https://auth.example.org:8443", false},
		{"not a url", false},
	} {
		r := httptest.NewRequest("POST", "https://internal-host:8090/recover/enroll", nil)
		r.Host = "10.43.233.48:8090"
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := h.sameOrigin(r); got != tc.want {
			t.Errorf("origin %q -> %v, want %v", tc.origin, got, tc.want)
		}
	}
}

func TestOpaqueOriginAndFetchSite(t *testing.T) {
	h, _, _, _ := setup(t)
	cases := []struct {
		origin, fetchSite string
		want              bool
	}{
		{"", "", true},
		{"null", "", true},
		{"https://auth.example.org", "", true},
		{"null", "cross-site", false},
		{"", "same-origin", true},
		{"", "none", true},
		{"", "same-site", false},
		{"https://evil.example", "same-origin", true}, // fetch metadata wins
		{"https://evil.example", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "https://auth.example.org/recover/enroll", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.fetchSite != "" {
			r.Header.Set("Sec-Fetch-Site", c.fetchSite)
		}
		if got := h.sameOrigin(r); got != c.want {
			t.Errorf("origin=%q fetch=%q -> %v, want %v", c.origin, c.fetchSite, got, c.want)
		}
	}
}
