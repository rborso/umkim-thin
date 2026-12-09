package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/backup"
	"github.com/rborso/umkim-thin/internal/catalog"
	"github.com/rborso/umkim-thin/internal/history"
)

// registerOps adds the remaining safe console operations: application PVC
// inspection/resize, the read-only secret-rotation inventory, the read-only
// network settings view, and the support bundle. Nothing here reads a Secret
// value or accepts an arbitrary command.
func registerOps(mux *http.ServeMux, installer *app.Installer, cat *catalog.Store, cfg app.Config,
	auth *consoleAuth, jobs *jobStore, auditLog, jobLog *history.Store, backups *backup.Manager,
	loadMail func() (consoleMailDelivery, error), diskAPI *storageAPI) {

	appNamespace := func(name string) (catalog.Entry, app.Status, error) {
		entry, ok := cat.Entry(name)
		if !ok {
			return catalog.Entry{}, app.Status{}, fmt.Errorf("no catalog entry named %s", name)
		}
		installed, err := installer.List()
		if err != nil {
			return entry, app.Status{}, err
		}
		installedOK := false
		for _, a := range installed {
			if a.Name == name {
				installedOK = true
				break
			}
		}
		if !installedOK {
			return entry, app.Status{}, fmt.Errorf("%s is not installed", name)
		}
		st, err := installer.Status(name, &entry)
		return entry, st, err
	}

	mux.HandleFunc("GET /api/apps/{name}/volumes", func(w http.ResponseWriter, r *http.Request) {
		entry, _, err := appNamespace(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		ns := installer.NamespaceFor(entry.Name, &entry)
		volumes, err := installer.Volumes(ns)
		if err != nil {
			http.Error(w, "cannot list volumes: "+err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]any{"app": entry.Name, "namespace": ns, "volumes": volumes})
	})

	mutating(mux, "POST /api/apps/{name}/volumes/{pvc}/expand", func(w http.ResponseWriter, r *http.Request) {
		entry, _, err := appNamespace(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var req struct {
			Size    string `json:"size"`
			Confirm bool   `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if !req.Confirm {
			http.Error(w, "confirm the volume expansion", http.StatusBadRequest)
			return
		}
		ns := installer.NamespaceFor(entry.Name, &entry)
		pvc := r.PathValue("pvc")
		vol, err := installer.ExpandVolume(ns, pvc, req.Size)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		audit(r, auth, "volume-expand", entry.Name, ns+"/"+pvc+" → "+req.Size)
		writeJSON(w, map[string]any{"ok": true, "volume": vol})
	})

	mux.HandleFunc("GET /api/secrets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, collectSecretStatus(cfg, loadMail))
	})

	mux.HandleFunc("GET /api/settings/network", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"ha":                            cfg.HA,
			"virtualIP":                     envOr("UMKIM_THIN_VIP", ""),
			"externalProxy":                 cfg.ExternalProxy,
			"podCIDR":                       cfg.PodCIDR,
			"serviceCIDR":                   cfg.ServiceCIDR,
			"dnsServiceIP":                  cfg.DNSServiceIP,
			"configClass":                   cfg.ConfigClass,
			"mediaClass":                    cfg.MediaClass,
			"mediaAccessMode":               cfg.MediaAccessMode,
			"trustedAccessEnabled":          cfg.TrustedAccessEnabled,
			"trustedManagementEnabled":      cfg.TrustedManagementEnabled,
			"trustedManagementCIDRs":        cfg.TrustedManagementCIDRs,
			"trustedManagementExcludeCIDRs": cfg.TrustedManagementExcludeCIDRs,
			"vpnSubnet":                     cfg.VPNSubnet,
			"vpnServerIP":                   cfg.VPNServerIP,
			"wireguardEndpoint":             effectiveWGConfig(cfg).Endpoint,
			"wireguardPort":                 effectiveWGConfig(cfg).Port,
			"editable":                      []string{"wireguardEndpoint"},
			"note": "Trusted-access CIDRs, the external proxy and the storage backend " +
				"are install-time values: changing them re-renders the platform values and " +
				"needs the installer, so the console shows them read-only.",
		})
	})

	mutating(mux, "POST /api/support-bundle", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		data, files, err := buildSupportBundle(cfg, installer, cat, jobs, auditLog, jobLog, backups, loadMail, diskAPI)
		if err != nil {
			http.Error(w, "cannot build the support bundle: "+err.Error(), http.StatusInternalServerError)
			return
		}
		audit(r, auth, "support-bundle", "", fmt.Sprintf("%d file(s), %d bytes", files, len(data)))
		name := "umkim-thin-support-" + time.Now().Format("20060102-150405") + ".tar.gz"
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		_, _ = w.Write(data)
	})
}

// collectSecretStatus reports presence and age, never a value. It is a
// read-only inventory: rotation stays a runbook action because most entries
// must be changed in more than one place at once.
func collectSecretStatus(cfg app.Config, loadMail func() (consoleMailDelivery, error)) map[string]any {
	now := time.Now()
	items := []map[string]any{}
	add := func(name, location, rotate string, path string, note string) {
		item := map[string]any{"name": name, "location": location, "rotate": rotate, "note": note}
		if info, err := os.Stat(path); err == nil {
			item["present"] = true
			item["modified"] = info.ModTime().UTC().Format(time.RFC3339)
			item["ageDays"] = int(now.Sub(info.ModTime()).Hours() / 24)
		} else {
			item["present"] = false
		}
		items = append(items, item)
	}

	secretsPath := filepath.Join(cfg.StateDir, "secrets.yml")
	if info, err := os.Stat(secretsPath); err == nil {
		keys, _ := secretKeys(secretsPath)
		type keyDef struct{ key, name, rotate, note string }
		defs := []keyDef{
			{"secret_lldap_admin_password", "LLDAP admin password", "installer", "Changes the directory admin; update secrets.yml and the identity release together."},
			{"secret_lldap_jwt", "LLDAP JWT signing key", "installer", "Rotation invalidates directory sessions; coordinate a restart."},
			{"secret_lldap_bind", "LLDAP bind account", "installer", "Service-account credential used by Authelia/the console."},
			{"secret_authelia_session", "Authelia session key", "installer", "Rotating it signs everyone out."},
			{"secret_authelia_storage", "Authelia storage-encryption key", "installer", "Do not rotate without a plan: existing encrypted storage may become unreadable."},
			{"secret_authelia_reset", "Authelia reset-password JWT", "installer", "Invalidates pending reset links."},
			{"secret_console_localadmin_password", "Console breakglass password", "install.sh", "Set with install.sh --set-console-password; the file is the source of truth."},
		}
		for _, d := range defs {
			item := map[string]any{"name": d.name, "location": "secrets.yml", "rotate": d.rotate, "note": d.note, "present": keys[d.key]}
			if _, ok := keys[d.key]; ok {
				item["modified"] = info.ModTime().UTC().Format(time.RFC3339)
				item["ageDays"] = int(now.Sub(info.ModTime()).Hours() / 24)
			}
			items = append(items, item)
		}
	} else {
		items = append(items, map[string]any{"name": "secrets.yml", "location": "console volume", "present": false,
			"rotate": "installer", "note": "The installer seed is missing; breakglass/directory credentials are not available on this console."})
	}

	add("Console session key", "console volume", "console restart", filepath.Join(cfg.StateDir, "console-session-key"),
		"Rotating it signs out existing console sessions.")
	add("OIDC HMAC secret", "console volume", "installer/identity", cfg.OIDCHmacFile,
		"Shared with Authelia; rotate identity values and restart the portal.")
	add("OIDC issuer key", "console volume", "installer/identity", cfg.OIDCKeyFile,
		"The JWT signing key for the portal; clients must accept the new key after a restart.")

	if loadMail != nil {
		item := map[string]any{"name": "SMTP credentials", "location": "umkim-thin-smtp Secret",
			"rotate": "console (Email tab)", "note": "Write-only; re-enter the configuration to replace it."}
		if _, err := loadMail(); err == nil {
			item["present"] = true
		} else {
			item["present"] = false
		}
		items = append(items, item)
	}

	appsState := filepath.Join(cfg.StateDir, "apps-state.json")
	if info, err := os.Stat(appsState); err == nil {
		clients := countOIDCClients(appsState)
		items = append(items, map[string]any{"name": "Application OIDC client secrets", "location": "apps-state.json",
			"present": clients > 0, "count": clients, "rotate": "per-app reinstall",
			"modified": info.ModTime().UTC().Format(time.RFC3339),
			"ageDays":  int(now.Sub(info.ModTime()).Hours() / 24),
			"note":     "Each app's client secret is minted at install and written to that app's Helm values; rotating one means reinstalling the app so both sides change together."})
	}

	sort.SliceStable(items, func(i, j int) bool {
		return items[i]["name"].(string) < items[j]["name"].(string)
	})
	return map[string]any{
		"at":    now.UTC().Format(time.RFC3339),
		"items": items,
		"note":  "Presence and age only. Values are never read into this response; rotation instructions are in docs/auth.md and docs/security-plan.md.",
	}
}

// secretKeys returns which secret_* keys exist in secrets.yml, never the values.
func secretKeys(path string) (map[string]bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "secret_") {
			continue
		}
		if i := strings.IndexAny(line, ": "); i > 0 {
			out[strings.TrimSpace(line[:i])] = true
		}
	}
	return out, nil
}

func countOIDCClients(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	// The contributions file is keyed by app name, not a fixed shape. Decode
	// generically and count entries whose contribution has an oidc object.
	var generic map[string]json.RawMessage
	if json.Unmarshal(raw, &generic) != nil {
		return 0
	}
	count := 0
	for _, entry := range generic {
		var c struct {
			OIDC json.RawMessage `json:"oidc"`
		}
		if json.Unmarshal(entry, &c) == nil && len(c.OIDC) > 0 && string(c.OIDC) != "null" {
			count++
		}
	}
	return count
}

// buildSupportBundle gathers diagnostics, status snapshots and history into a
// bounded tar.gz. Every text payload is scrubbed of known secret values before
// it is written; no Secret object, kubeconfig or private key is included.
func buildSupportBundle(cfg app.Config, installer *app.Installer, cat *catalog.Store, jobs *jobStore,
	auditLog, jobLog *history.Store, backups *backup.Manager,
	loadMail func() (consoleMailDelivery, error), diskAPI *storageAPI) ([]byte, int, error) {

	redact := collectRedactValues(cfg)

	files := []bundleFile{}
	checkJSON := func(name string, v any) {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return
		}
		files = append(files, bundleFile{name: name, data: raw})
	}

	checkJSON("diagnostics.json", runDiagnostics(installer, cfg, backups, loadMail, diskAPI))
	checkJSON("cluster.json", collectCluster(cfg, diskAPI))
	checkJSON("tls.json", collectTLS(cfg))

	apps := []appStatus{}
	if installed, err := installer.List(); err == nil {
		for _, a := range installed {
			entry, ok := cat.Entry(a.Name)
			if !ok {
				continue
			}
			st, err := installer.Status(a.Name, &entry)
			if err != nil {
				continue
			}
			apps = append(apps, appStatus{Status: st})
		}
	}
	checkJSON("apps.json", apps)

	if classes, err := installer.StorageClasses(); err == nil {
		checkJSON("storage-classes.json", classes)
	}

	settings := map[string]any{
		"version": cfg.Version, "gitSHA": cfg.GitSHA, "zone": cfg.Zone, "tenant": cfg.Tenant,
		"portalHost": cfg.PortalHost, "homeHost": cfg.HomeHost, "directoryURL": cfg.DirectoryURL,
		"ha": cfg.HA, "externalProxy": cfg.ExternalProxy,
		"configClass": cfg.ConfigClass, "mediaClass": cfg.MediaClass, "mediaAccessMode": cfg.MediaAccessMode,
		"podCIDR": cfg.PodCIDR, "serviceCIDR": cfg.ServiceCIDR, "dnsServiceIP": cfg.DNSServiceIP,
		"trustedAccessEnabled": cfg.TrustedAccessEnabled, "trustedManagementEnabled": cfg.TrustedManagementEnabled,
		"trustedManagementCIDRs": cfg.TrustedManagementCIDRs, "vpnSubnet": cfg.VPNSubnet,
		"wireguardEndpoint": effectiveWGConfig(cfg).Endpoint,
	}
	checkJSON("settings.json", settings)

	auditData := entriesJSONL(auditAll())
	if auditLog != nil {
		auditData = readFiles(auditLog.Files())
	}
	files = append(files, bundleFile{name: "audit.jsonl", data: auditData})
	jobData := jobsJSONL(jobs.list())
	if jobLog != nil {
		jobData = readFiles(jobLog.Files())
	}
	files = append(files, bundleFile{name: "jobs.jsonl", data: jobData})

	var platform strings.Builder
	for _, args := range [][]string{{"version"}, {"version", "--output=yaml"}} {
		if out, err := kubectlText(cfg, 20*time.Second, args...); err == nil {
			platform.WriteString("kubectl " + strings.Join(args, " ") + "\n" + out + "\n")
		}
	}
	if jobLog != nil {
		platform.WriteString(fmt.Sprintf("history: %d retained job file(s)\n", len(jobLog.Files())))
	}
	files = append(files, bundleFile{name: "platform.txt", data: []byte(platform.String())})

	if out, err := kubectlText(cfg, 30*time.Second, "get", "events", "-A", "--sort-by=.lastTimestamp", "-o", "wide"); err == nil {
		if len(out) > 2<<20 {
			out = out[len(out)-(2<<20):]
		}
		files = append(files, bundleFile{name: "events.txt", data: []byte(out)})
	}

	// Redact every payload with the values discovered on this console.
	for i := range files {
		files[i].data = scrub(files[i].data, redact)
	}

	// Manifest last, after the payload list is known.
	manifest := map[string]any{
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"version":     cfg.Version,
		"gitSHA":      cfg.GitSHA,
		"zone":        cfg.Zone,
		"ha":          cfg.HA,
		"files":       bundleNames(files),
		"note":        "Diagnostics, read-only status and sanitized history; no Secret values.",
	}
	raw, _ := json.MarshalIndent(manifest, "", "  ")
	files = append(files, bundleFile{name: "manifest.json", data: raw})

	data, err := tarGz(files)
	if err != nil {
		return nil, 0, err
	}
	return data, len(files), nil
}

type bundleFile struct {
	name string
	data []byte
}

func bundleNames(files []bundleFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.name)
	}
	return out
}

const bundleMaxUncompressed = 16 << 20

func tarGz(files []bundleFile) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	now := time.Now()
	total := 0
	for _, f := range files {
		data := f.data
		if total+len(data) > bundleMaxUncompressed {
			data = append(data[:max(0, bundleMaxUncompressed-total)], []byte("\n… truncated by the support bundle size cap\n")...)
		}
		total += len(data)
		hdr := &tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(data)), ModTime: now}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readFiles(paths []string) []byte {
	var out []byte
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		out = append(out, raw...)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
	}
	return out
}

func jobsJSONL(list []job) []byte {
	var out []byte
	for _, j := range list {
		raw, err := json.Marshal(j)
		if err != nil {
			continue
		}
		out = append(out, raw...)
		out = append(out, '\n')
	}
	return out
}

func entriesJSONL(entries []auditEntry) []byte {
	var out []byte
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			continue
		}
		out = append(out, raw...)
		out = append(out, '\n')
	}
	return out
}

// collectRedactValues finds the values that must not reach a support bundle.
// It reads the local seed and app state, not the cluster: the bundle itself
// never asks the API server for a Secret.
func collectRedactValues(cfg app.Config) []string {
	var values []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= 6 && !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(cfg.StateDir, "secrets.yml")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "secret_") {
				continue
			}
			if i := strings.Index(line, ":"); i > 0 {
				val := strings.TrimSpace(line[i+1:])
				val = strings.Trim(val, `"'`)
				add(val)
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(cfg.StateDir, "apps-state.json")); err == nil {
		var generic any
		if json.Unmarshal(raw, &generic) == nil {
			walkSecretStrings(generic, "", add)
		}
	}
	if raw, err := os.ReadFile("/run/umkim-thin-mail/smtp.json"); err == nil {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			for k, v := range m {
				if s, ok := v.(string); ok && strings.Contains(strings.ToLower(k), "password") {
					add(s)
				}
			}
		}
	}
	for _, p := range []string{filepath.Join(cfg.StateDir, "console-session-key"), cfg.OIDCHmacFile} {
		if raw, err := os.ReadFile(p); err == nil {
			add(string(raw))
		}
	}
	return values
}

func walkSecretStrings(v any, key string, add func(string)) {
	switch t := v.(type) {
	case map[string]any:
		for k, vv := range t {
			walkSecretStrings(vv, k, add)
		}
	case []any:
		for _, vv := range t {
			walkSecretStrings(vv, key, add)
		}
	case string:
		lower := strings.ToLower(key)
		for _, marker := range []string{"secret", "password", "token", "hmac", "privatekey"} {
			if strings.Contains(lower, marker) {
				add(t)
				return
			}
		}
	}
}

var genericSecretRE = regexp.MustCompile(`(?im)((?:password|secret|token|apikey|api_key|private_key|privatekey)[=:]\s*)([^\s"',]+)`)

func scrub(data []byte, values []string) []byte {
	out := data
	for _, v := range values {
		out = bytes.ReplaceAll(out, []byte(v), []byte("[redacted]"))
	}
	out = genericSecretRE.ReplaceAll(out, []byte("$1[redacted]"))
	return out
}
