package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutheliaThemeDefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identity-settings.yml")
	in := New(Config{IdentitySettings: path})
	theme, err := in.AutheliaTheme()
	if err != nil || theme != DefaultAutheliaTheme {
		t.Fatalf("missing theme = %q, %v; want dark", theme, err)
	}
	for _, s := range []string{"DARK", " light ", "grey", "auto"} {
		if !AutheliaThemeValid(s) {
			t.Errorf("theme %q should be valid", s)
		}
	}
	for _, s := range []string{"", "blue", "system"} {
		if AutheliaThemeValid(s) {
			t.Errorf("theme %q should be invalid", s)
		}
	}

	if err := os.WriteFile(path, []byte("authelia:\n  theme: light\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if theme, err := in.AutheliaTheme(); err != nil || theme != "light" {
		t.Fatalf("light theme = %q, %v", theme, err)
	}
	if err := os.WriteFile(path, []byte("authelia:\n  theme: blue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.AutheliaTheme(); err == nil || !strings.Contains(err.Error(), "unknown Authelia theme") {
		t.Fatalf("invalid theme error = %v", err)
	}
}

func TestAutheliaMFADefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identity-settings.yml")
	in := New(Config{IdentitySettings: path})
	mode, err := in.AutheliaMFA()
	if err != nil || mode != DefaultAutheliaMFA {
		t.Fatalf("missing mode = %q, %v; want off", mode, err)
	}
	for _, s := range []string{"OFF", " optional ", "required"} {
		if !AutheliaMFAValid(s) {
			t.Errorf("mode %q should be valid", s)
		}
	}
	for _, s := range []string{"", "always", "two_factor"} {
		if AutheliaMFAValid(s) {
			t.Errorf("mode %q should be invalid", s)
		}
	}
	if err := os.WriteFile(path, []byte("authelia:\n  mfa:\n    mode: required\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if mode, err := in.AutheliaMFA(); err != nil || mode != "required" {
		t.Fatalf("required mode = %q, %v", mode, err)
	}
	if err := os.WriteFile(path, []byte("authelia:\n  mfa:\n    mode: always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.AutheliaMFA(); err == nil || !strings.Contains(err.Error(), "unknown Authelia MFA mode") {
		t.Fatalf("invalid mode error = %v", err)
	}
}

func TestSetAutheliaMFAKeepsTheme(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity-settings.yml")
	in := New(Config{
		IdentitySettings: path,
		IdentityValues:   "/nonexistent/identity-values.yml",
		IdentityChart:    "/nonexistent/identity-chart",
		Helm:             "/bin/true",
	})
	if err := in.SetAutheliaTheme("light"); err != nil {
		t.Fatal(err)
	}
	if err := in.SetAutheliaMFA("optional"); err != nil {
		t.Fatal(err)
	}
	mode, err := in.AutheliaMFA()
	if err != nil || mode != "optional" {
		t.Fatalf("saved mode = %q, %v", mode, err)
	}
	theme, err := in.AutheliaTheme()
	if err != nil || theme != "light" {
		t.Fatalf("theme after MFA change = %q, %v; want light", theme, err)
	}
	if err := in.SetAutheliaMFA("always"); err == nil {
		t.Fatal("an invalid mode was accepted")
	}
	if mode, _ := in.AutheliaMFA(); mode != "optional" {
		t.Fatalf("an invalid Set changed the saved mode to %q", mode)
	}
}

func TestSetAutheliaThemeWritesConsoleSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity-settings.yml")
	in := New(Config{
		IdentitySettings: path,
		IdentityValues:   "/nonexistent/identity-values.yml",
		IdentityChart:    "/nonexistent/identity-chart",
		Helm:             "/bin/true",
	})
	if err := in.SetAutheliaTheme("light"); err != nil {
		t.Fatal(err)
	}
	theme, err := in.AutheliaTheme()
	if err != nil || theme != "light" {
		t.Fatalf("saved theme = %q, %v", theme, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings file mode = %v, %v; want 0600", info, err)
	}
	if err := in.SetAutheliaTheme("blue"); err == nil {
		t.Fatal("an invalid theme was accepted")
	}
	if theme, _ := in.AutheliaTheme(); theme != "light" {
		t.Fatalf("an invalid Set changed the saved theme to %q", theme)
	}
}
