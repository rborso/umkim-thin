package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rborso/umkim-thin/internal/app"
)

func TestDiagHosts(t *testing.T) {
	t.Setenv("UMKIM_THIN_CONSOLE_HOST", "")
	cfg := app.Config{Zone: "example.com", PortalHost: "auth.example.com", HomeHost: "home.example.com"}
	got := diagHosts(cfg)
	want := []string{"auth.example.com", "console.example.com", "home.example.com"}
	if len(got) != len(want) {
		t.Fatalf("hosts = %v; want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hosts = %v; want %v", got, want)
		}
	}
}

func TestCheckMailStates(t *testing.T) {
	if got := checkMail(func() (consoleMailDelivery, error) {
		return consoleMailDelivery{}, errMailNotConfigured
	}); got.Status != "warn" || got.Detail != "not configured" {
		t.Fatalf("not configured = %+v", got)
	}
	if got := checkMail(func() (consoleMailDelivery, error) {
		return consoleMailDelivery{}, errors.New("bad secret")
	}); got.Status != "fail" || got.Detail != "bad secret" {
		t.Fatalf("misconfigured = %+v", got)
	}
	if got := checkMail(func() (consoleMailDelivery, error) {
		return consoleMailDelivery{transport: "submissions", host: "smtp.example.org:465", from: "sender@example.org"}, nil
	}); got.Status != "ok" || got.Detail != "submissions smtp.example.org:465 · from sender@example.org" {
		t.Fatalf("configured = %+v", got)
	}
}

func TestSanitizeTLSError(t *testing.T) {
	got := sanitizeTLSError(fmt.Errorf("%0900d", 0))
	if !strings.HasSuffix(got, "…") || len(got) > 170 {
		t.Fatalf("long error was not truncated: %d", len(got))
	}
	if done := sanitizeTLSError(errors.New("short")); done != "short" {
		t.Fatalf("short error = %q", done)
	}
}

func TestIdentitySummarySeparatesCompletedJobs(t *testing.T) {
	pods := []identityPod{
		{Name: "lldap", Phase: "Running"},
		{Name: "authelia", Phase: "Running"},
		{Name: "bind", Phase: "Succeeded"},
		{Name: "sync", Phase: "Succeeded"},
	}
	running, completed, notReady := identitySummary(pods)
	if running != 2 || completed != 2 || len(notReady) != 0 {
		t.Fatalf("summary = %d running, %d completed, %v notReady", running, completed, notReady)
	}

	running, completed, notReady = identitySummary([]identityPod{
		{Name: "authelia", Phase: "Pending"},
		{Name: "valkey", Phase: "Failed"},
	})
	if running != 0 || completed != 0 || len(notReady) != 2 {
		t.Fatalf("summary = %d running, %d completed, %v notReady", running, completed, notReady)
	}
}
