package main

import (
	"testing"

	"github.com/rborso/umkim-thin/internal/app"
)

func TestWGEndpointOverride(t *testing.T) {
	cfg := app.Config{StateDir: t.TempDir()}
	t.Setenv("UMKIM_THIN_WG_ENDPOINT", "env.example.com")
	t.Setenv("UMKIM_THIN_WG_PORT", "51820")
	if got := effectiveWGConfig(cfg).Endpoint; got != "env.example.com:51820" {
		t.Fatalf("environment endpoint = %q", got)
	}
	if err := saveWGEndpoint(cfg, "vpn.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := loadWGEndpoint(cfg); got != "vpn.example.com" {
		t.Fatalf("loaded = %q", got)
	}
	if got := effectiveWGConfig(cfg).Endpoint; got != "vpn.example.com:51820" {
		t.Fatalf("override = %q", got)
	}
	if err := saveWGEndpoint(cfg, ""); err != nil {
		t.Fatal(err)
	}
	if got := effectiveWGConfig(cfg).Endpoint; got != "env.example.com:51820" {
		t.Fatalf("cleared override = %q", got)
	}
}
