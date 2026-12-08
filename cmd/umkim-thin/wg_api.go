package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/wg"
)

type wgEndpointSettings struct {
	Endpoint string `json:"endpoint,omitempty"`
}

func wgSettingsPath(cfg app.Config) string {
	return filepath.Join(cfg.StateDir, "wg-settings.json")
}

func loadWGEndpoint(cfg app.Config) string {
	raw, err := os.ReadFile(wgSettingsPath(cfg))
	if err != nil {
		return ""
	}
	var s wgEndpointSettings
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s.Endpoint)
}

func saveWGEndpoint(cfg app.Config, endpoint string) error {
	raw, err := json.Marshal(wgEndpointSettings{Endpoint: endpoint})
	if err != nil {
		return err
	}
	path := wgSettingsPath(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// effectiveWGConfig is the one place the console applies the runtime endpoint
// override. The CLI keeps using the environment/config.env value.
func effectiveWGConfig(cfg app.Config) wg.Config {
	c := wg.ConfigFromEnv()
	if ep := loadWGEndpoint(cfg); ep != "" {
		c.Endpoint = wg.NormalizeEndpoint(ep, c.Port)
	}
	return c
}

func registerWGAPI(mux *http.ServeMux, cfg app.Config, auth *consoleAuth) {
	mux.HandleFunc("GET /api/wg/settings", func(w http.ResponseWriter, r *http.Request) {
		c := effectiveWGConfig(cfg)
		writeJSON(w, map[string]any{
			"endpoint":             c.Endpoint,
			"port":                 c.Port,
			"subnet":               c.Subnet,
			"trustedAccessEnabled": cfg.TrustedAccessEnabled,
		})
	})
	mutating(mux, "PUT /api/wg/settings", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var req struct {
			Endpoint string `json:"endpoint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		base := wg.ConfigFromEnv()
		raw := strings.TrimSpace(req.Endpoint)
		endpoint := ""
		if raw != "" {
			endpoint = wg.NormalizeEndpoint(raw, base.Port)
			if endpoint == "" {
				http.Error(w, "endpoint must be host or host:port", http.StatusBadRequest)
				return
			}
		}
		if err := saveWGEndpoint(cfg, endpoint); err != nil {
			http.Error(w, "saving the WireGuard endpoint: "+err.Error(), http.StatusInternalServerError)
			return
		}
		audit(r, auth, "wg-endpoint", "", "endpoint="+endpoint)
		c := effectiveWGConfig(cfg)
		writeJSON(w, map[string]any{
			"endpoint":             c.Endpoint,
			"port":                 c.Port,
			"subnet":               c.Subnet,
			"trustedAccessEnabled": cfg.TrustedAccessEnabled,
		})
	})
}
