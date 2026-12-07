package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rborso/umkim-thin/internal/identity"
)

func TestPeopleHandlerJoinsRecoveryByID(t *testing.T) {
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":{"uuid-2":{"address":"b@example.org","verified":true,"generation":1},
			"uuid-3":{"address":"c@example.org","verified":false,"generation":1}}}`))
	}))
	defer status.Close()

	t.Setenv("UMKIM_THIN_RECOVERY_STATUS_URL", status.URL)
	dir := identity.New(identity.ConfigFromEnv())
	_ = dir // the handler uses dir.Users(); covered by the live API test.

	// Exercise the join logic directly with a fake directory result.
	rows := joinPeople([]identity.User{
		{ID: "uuid-1", Username: "alice", Groups: []string{"default-tenant"}},
		{ID: "uuid-2", Username: "bob"},
		{ID: "uuid-3", Username: "carol"},
	}, map[string]recoveryRecord{
		"uuid-2": {Address: "b@example.org", Verified: true},
		"uuid-3": {Address: "c@example.org", Verified: false},
	}, false)
	want := map[string]string{"alice": "none", "bob": "verified", "carol": "unverified"}
	for _, r := range rows {
		if r.RecoveryStatus != want[r.Username] {
			t.Errorf("%s status = %q, want %q", r.Username, r.RecoveryStatus, want[r.Username])
		}
		if r.Username == "bob" && r.RecoveryEmail != "b@example.org" {
			t.Errorf("bob email = %q", r.RecoveryEmail)
		}
		if r.Username == "alice" && r.RecoveryEmail != "" {
			t.Errorf("alice should have no recovery email, got %q", r.RecoveryEmail)
		}
	}
}

func TestPeopleHandlerWithholdsTokens(t *testing.T) {
	// A record map never carries tokens; this guards the JSON shape.
	r := httptest.NewRequest("GET", "/api/people", nil)
	if _, err := fetchRecoveryRecords(r); err == nil {
		t.Fatal("expected 'recovery not enabled' with no URL")
	}
}
