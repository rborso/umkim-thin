package recovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLLDAPLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/simple/login":
			_, _ = w.Write([]byte(`{"token":"temporary-token"}`))
		case "/api/graphql":
			if r.Header.Get("Authorization") != "Bearer temporary-token" {
				t.Error("missing directory service token")
			}
			_, _ = w.Write([]byte(`{"data":{"users":[{"id":"alice","uuid":"uuid-1","groups":[{"displayName":"recovery-users"}]}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := LLDAPDirectory{BaseURL: server.URL, Username: "service", Password: "password"}
	a, err := d.ByUsername(context.Background(), "ALICE")
	if err != nil || a.ID != "uuid-1" || len(a.Groups) != 1 || a.Groups[0] != "recovery-users" {
		t.Fatalf("username lookup = %+v, %v", a, err)
	}
	a, err = d.ByID(context.Background(), "uuid-1")
	if err != nil || a.Username != "alice" {
		t.Fatalf("ID lookup = %+v, %v", a, err)
	}
	if _, err := d.ByID(context.Background(), "other"); err == nil {
		t.Fatal("unknown ID accepted")
	}
}

func TestLLDAPErrorsDoNotLeak(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/simple/login" {
			_, _ = w.Write([]byte(`{"token":"sensitive-token"}`))
		} else {
			_, _ = w.Write([]byte(`{"errors":[{"message":"sensitive-token sensitive-password"}]}`))
		}
	}))
	defer server.Close()
	d := LLDAPDirectory{BaseURL: server.URL, Username: "service", Password: "sensitive-password"}
	_, err := d.ByID(context.Background(), "id")
	if err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsanitized error: %v", err)
	}
	d.BaseURL = "http://service:sensitive-password@example.org"
	if _, err := d.ByID(context.Background(), "id"); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsanitized URL error: %v", err)
	}
}
