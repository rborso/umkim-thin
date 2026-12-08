package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rborso/umkim-thin/internal/app"
)

func TestChooseComponent(t *testing.T) {
	st := app.Status{Components: []app.Component{
		{Kind: "Deployment", Name: "web", Ready: "1/1", Status: "ready"},
		{Kind: "StatefulSet", Name: "db", Ready: "1/1", Status: "ready"},
		{Kind: "Job", Name: "migrate", Ready: "1/1", Status: "complete"},
	}}
	for _, tt := range []struct {
		requested string
		wantKind  string
		wantName  string
	}{
		{"", "Deployment", "web"},
		{"Deployment/web", "Deployment", "web"},
		{"StatefulSet/db", "StatefulSet", "db"},
		{"Job/migrate", "Job", "migrate"},
	} {
		kind, name, err := chooseComponent(tt.requested, st)
		if err != nil || kind != tt.wantKind || name != tt.wantName {
			t.Errorf("chooseComponent(%q) = %q/%q, %v; want %q/%q",
				tt.requested, kind, name, err, tt.wantKind, tt.wantName)
		}
	}
	if _, _, err := chooseComponent("Deployment/nope", st); err == nil {
		t.Fatal("unknown component was accepted")
	}
	if _, _, err := chooseComponent("", app.Status{}); err == nil {
		t.Fatal("empty status was accepted")
	}
}

func TestParseTail(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"", 200, true}, {"1", 1, true}, {"2000", 2000, true},
		{"0", 0, false}, {"2001", 0, false}, {"x", 0, false},
	} {
		got, err := parseTail(tt.in)
		if (err == nil) != tt.ok || (err == nil && got != tt.want) {
			t.Errorf("parseTail(%q) = %d, %v; want %d ok=%t", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

func TestComponentRef(t *testing.T) {
	for _, tt := range []struct{ kind, name, want string }{
		{"Deployment", "web", "deploy/web"},
		{"StatefulSet", "db", "sts/db"},
		{"DaemonSet", "agent", "ds/agent"},
		{"Job", "migrate", "job/migrate"},
	} {
		if got := componentRef(tt.kind, tt.name); got != tt.want {
			t.Errorf("componentRef(%q,%q) = %q; want %q", tt.kind, tt.name, got, tt.want)
		}
	}
}

func TestEventTime(t *testing.T) {
	a := eventTime("2026-12-08T05:00:00Z", "")
	b := eventTime("", "2026-12-08T05:01:00Z")
	if !a.Before(b) {
		t.Fatalf("event ordering: %s !< %s", a, b)
	}
	if got := eventTime("", ""); !got.IsZero() {
		t.Fatalf("empty event time = %s", got)
	}
}

func TestAppOpsRoutesRequireSameOrigin(t *testing.T) {
	// A request without the console session must not reach the handlers.
	mux := http.NewServeMux()
	auth := &consoleAuth{key: []byte("console-test-key")}
	handler := auth.requireAuth(mux)
	r := httptest.NewRequest("GET", "https://console.example.org/api/diagnostics", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated diagnostics = %d", w.Code)
	}
}
