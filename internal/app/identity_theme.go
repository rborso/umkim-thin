package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// AutheliaThemes are the theme values understood by Authelia 4.38.
var AutheliaThemes = []string{"dark", "light", "grey", "auto"}

// DefaultAutheliaTheme keeps the portal dark when no console setting exists.
const DefaultAutheliaTheme = "dark"

// NormalizeAutheliaTheme lowercases and trims a theme name.
func NormalizeAutheliaTheme(theme string) string {
	return strings.ToLower(strings.TrimSpace(theme))
}

// AutheliaThemeValid reports whether Authelia accepts the theme.
func AutheliaThemeValid(theme string) bool {
	theme = NormalizeAutheliaTheme(theme)
	for _, t := range AutheliaThemes {
		if theme == t {
			return true
		}
	}
	return false
}

// AutheliaMFAModes are the operator choices for the second factor.
//
//	off:      no TOTP enrolment and no challenge (the default).
//	optional: TOTP is available; only the required group is challenged.
//	required: every protected route and OIDC client needs a second factor.
var AutheliaMFAModes = []string{"off", "optional", "required"}

// DefaultAutheliaMFA keeps existing installs at one factor.
const DefaultAutheliaMFA = "off"

// NormalizeAutheliaMFA lowercases and trims a mode name.
func NormalizeAutheliaMFA(mode string) string {
	return strings.ToLower(strings.TrimSpace(mode))
}

// AutheliaMFAValid reports whether the console and chart accept the mode.
func AutheliaMFAValid(mode string) bool {
	mode = NormalizeAutheliaMFA(mode)
	for _, m := range AutheliaMFAModes {
		if mode == m {
			return true
		}
	}
	return false
}

type autheliaSettings struct {
	Authelia struct {
		Theme string `yaml:"theme"`
		MFA   struct {
			Mode string `yaml:"mode"`
		} `yaml:"mfa"`
	} `yaml:"authelia"`
}

// readAutheliaSettings reads the console-owned values layer. A missing file is
// not an error: the chart defaults apply.
func (in *Installer) readAutheliaSettings() (autheliaSettings, error) {
	var s autheliaSettings
	if in.cfg.IdentitySettings == "" {
		return s, nil
	}
	raw, err := os.ReadFile(in.cfg.IdentitySettings)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("reading the Authelia settings: %w", err)
	}
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("reading the Authelia settings: %w", err)
	}
	return s, nil
}

// AutheliaTheme reads the console-owned theme override. Missing or empty means
// the chart default (dark).
func (in *Installer) AutheliaTheme() (string, error) {
	s, err := in.readAutheliaSettings()
	if err != nil {
		return "", err
	}
	theme := NormalizeAutheliaTheme(s.Authelia.Theme)
	if theme == "" {
		return DefaultAutheliaTheme, nil
	}
	if !AutheliaThemeValid(theme) {
		return "", fmt.Errorf("unknown Authelia theme %q", theme)
	}
	return theme, nil
}

// AutheliaMFA reads the console-owned second-factor mode. Missing means off.
func (in *Installer) AutheliaMFA() (string, error) {
	s, err := in.readAutheliaSettings()
	if err != nil {
		return "", err
	}
	mode := NormalizeAutheliaMFA(s.Authelia.MFA.Mode)
	if mode == "" {
		return DefaultAutheliaMFA, nil
	}
	if !AutheliaMFAValid(mode) {
		return "", fmt.Errorf("unknown Authelia MFA mode %q", mode)
	}
	return mode, nil
}

// writeAutheliaSettings persists the console-owned values file (not
// identity-values.yml: the console seed overwrites that on every restart) and
// rolls the identity release. All independent values layers are included so a
// change cannot drop OIDC clients or the default certificate. A failed roll is
// rolled back on disk.
func (in *Installer) writeAutheliaSettings(s autheliaSettings) error {
	if in.cfg.IdentitySettings == "" {
		return fmt.Errorf("identity settings path is not configured")
	}
	if s.Authelia.Theme == "" {
		s.Authelia.Theme = DefaultAutheliaTheme
	}
	if s.Authelia.MFA.Mode == "" {
		s.Authelia.MFA.Mode = DefaultAutheliaMFA
	}
	raw, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(in.cfg.IdentitySettings), 0o755); err != nil {
		return err
	}
	prev, prevErr := os.ReadFile(in.cfg.IdentitySettings)
	hadPrev := prevErr == nil
	tmp := in.cfg.IdentitySettings + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, in.cfg.IdentitySettings); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := in.applyIdentityOverlays(); err != nil {
		if hadPrev {
			_ = os.WriteFile(in.cfg.IdentitySettings, prev, 0o600)
		} else {
			_ = os.Remove(in.cfg.IdentitySettings)
		}
		return err
	}
	return nil
}

// SetAutheliaTheme persists the theme and keeps any MFA choice in the same
// file; the two settings share the layer.
func (in *Installer) SetAutheliaTheme(theme string) error {
	theme = NormalizeAutheliaTheme(theme)
	if !AutheliaThemeValid(theme) {
		return fmt.Errorf("unknown Authelia theme %q (use dark, light, grey or auto)", theme)
	}
	s, err := in.readAutheliaSettings()
	if err != nil {
		return err
	}
	s.Authelia.Theme = theme
	return in.writeAutheliaSettings(s)
}

// SetAutheliaMFA persists the second-factor mode. Changing it rolls Authelia;
// existing sessions stay valid, so enforcement applies to new authentications
// (and to any request the new rules challenge).
func (in *Installer) SetAutheliaMFA(mode string) error {
	mode = NormalizeAutheliaMFA(mode)
	if !AutheliaMFAValid(mode) {
		return fmt.Errorf("unknown Authelia MFA mode %q (use off, optional or required)", mode)
	}
	s, err := in.readAutheliaSettings()
	if err != nil {
		return err
	}
	s.Authelia.MFA.Mode = mode
	return in.writeAutheliaSettings(s)
}

// ReconcileIdentityOverlays reapplies console-owned identity values after an
// installer/Ansible run. Those runs use identity-values.yml (installer-owned)
// and cannot see the console PVC, so without this a theme, default certificate,
// or the apps' contributed values would silently revert on the next platform
// update.
//
// identity-apps.yml counts: it carries every app's OIDC client and public-path
// bypass rule. An Ansible run re-installs the identity release from the base
// values only, which drops all of them - Nextcloud's share links start being
// challenged by the portal, and no OIDC app can complete a login. Only the
// settings/certs overlays were re-applied, so that revert persisted until the
// next console-driven install.
func (in *Installer) ReconcileIdentityOverlays() error {
	if !fileExists(in.cfg.IdentityApps) &&
		!fileExists(in.cfg.IdentitySettings) &&
		!fileExists(in.cfg.IdentityCerts) {
		return nil
	}
	if fileExists(in.cfg.IdentitySettings) {
		if _, err := in.AutheliaTheme(); err != nil {
			return err
		}
		if _, err := in.AutheliaMFA(); err != nil {
			return err
		}
	}
	return in.applyIdentityOverlays()
}

func (in *Installer) applyIdentityOverlays() error {
	args := in.identityHelmArgs()
	args = append(args, "--wait", "--timeout", "15m")
	if out, err := in.run(in.cfg.Helm, args...); err != nil {
		return fmt.Errorf("applying identity overlays: %w\n%s", err, out)
	}
	return nil
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// identityHelmArgs builds the complete identity upgrade command. The base
// values are installer-owned; apps/certs/settings are console-owned layers.
func (in *Installer) identityHelmArgs() []string {
	args := []string{"upgrade", "--install", "identity", in.cfg.IdentityChart,
		"--namespace", in.cfg.IdentityNS,
		"--kubeconfig", in.cfg.Kubeconfig,
		"--values", in.cfg.IdentityValues}
	for _, p := range []string{in.cfg.IdentityApps, in.cfg.IdentityCerts, in.cfg.IdentitySettings} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			args = append(args, "--values", p)
		}
	}
	return args
}
