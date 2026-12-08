package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/history"
)

func TestSecretKeysNeverReturnValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.yml")
	raw := `secret_lldap_admin_password: "super-secret-value"
secret_authelia_session: "another-secret"
plain_setting: "not-a-secret"
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := secretKeys(path)
	if err != nil {
		t.Fatal(err)
	}
	if !keys["secret_lldap_admin_password"] || !keys["secret_authelia_session"] {
		t.Fatalf("missing keys: %v", keys)
	}
	if keys["plain_setting"] {
		t.Fatalf("non-secret key reported: %v", keys)
	}
	for k := range keys {
		if strings.Contains(k, "super-secret-value") || strings.Contains(k, "another-secret") {
			t.Fatalf("key map leaked a value: %v", keys)
		}
	}
}

func TestCollectSecretStatusDoesNotEmitValues(t *testing.T) {
	dir := t.TempDir()
	secrets := `secret_lldap_admin_password: "admin-value-xyz"
secret_console_localadmin_password: "breakglass-xyz"
`
	if err := os.WriteFile(filepath.Join(dir, "secrets.yml"), []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := app.Config{StateDir: dir}
	out := collectSecretStatus(cfg, nil)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"admin-value-xyz", "breakglass-xyz"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Fatalf("secret status leaked %q: %s", leak, raw)
		}
	}
	if !bytes.Contains(raw, []byte("LLDAP admin password")) {
		t.Fatalf("inventory missing known key: %s", raw)
	}
}

func TestCollectRedactValuesFindsSeedAndAppSecrets(t *testing.T) {
	dir := t.TempDir()
	secrets := `secret_authelia_session: "session-value-123"
`
	if err := os.WriteFile(filepath.Join(dir, "secrets.yml"), []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	state := `{"homebox":{"oidc":{"clientId":"app","clientSecret":"client-secret-xyz"}}}`
	if err := os.WriteFile(filepath.Join(dir, "apps-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	values := collectRedactValues(app.Config{StateDir: dir})
	joined := strings.Join(values, "\n")
	for _, want := range []string{"session-value-123", "client-secret-xyz"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("redact list missing %q: %v", want, values)
		}
	}
}

func TestScrubRemovesKnownAndGenericSecrets(t *testing.T) {
	in := []byte("ok: visible\npassword: hunter2\nclient_secret=abc123\nknown=session-value-123\n")
	out := scrub(in, []string{"session-value-123"})
	for _, leak := range []string{"hunter2", "abc123", "session-value-123"} {
		if bytes.Contains(out, []byte(leak)) {
			t.Fatalf("scrub left %q in %q", leak, out)
		}
	}
	if !bytes.Contains(out, []byte("visible")) {
		t.Fatalf("scrub removed non-secret data: %q", out)
	}
}

func TestTarGzIsBounded(t *testing.T) {
	files := []bundleFile{
		{name: "a.txt", data: bytes.Repeat([]byte("a"), 1<<20)},
		{name: "b.txt", data: bytes.Repeat([]byte("b"), bundleMaxUncompressed)},
	}
	data, err := tarGz(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("empty archive")
	}
}

func TestAuditPersistsAcrossRestart(t *testing.T) {
	oldStore := auditStore
	defer func() { auditStore = oldStore }()
	auditRing.mu.Lock()
	auditRing.entries = nil
	auditRing.mu.Unlock()

	store := history.New(filepath.Join(t.TempDir(), "audit.jsonl"), 0, 2)
	auditStore = store
	recordAudit("admin", "volume-expand", "homebox", "ns/pvc 5Gi")
	if _, err := store.ReadAll(); err != nil {
		t.Fatal(err)
	}
	// Simulate a restart: clear the ring and prime from the volume.
	auditRing.mu.Lock()
	auditRing.entries = nil
	auditRing.mu.Unlock()
	primeAuditRing(store)
	entries := auditEntries(10)
	if len(entries) != 1 || entries[0].Action != "volume-expand" {
		t.Fatalf("reloaded entries = %+v", entries)
	}
}

func TestJobHistoryPersistsAcrossRestart(t *testing.T) {
	store := history.New(filepath.Join(t.TempDir(), "jobs.jsonl"), 0, 2)
	jobs := newJobStore(store)
	j := jobs.start("install", "homebox", func(func(string)) (any, error) {
		return map[string]string{"ok": "yes"}, nil
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := jobs.get(j.ID)
		if ok && got.Finished != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	reloaded := newJobStore(store)
	list := reloaded.list()
	if len(list) != 1 || list[0].ID != j.ID || list[0].Finished == nil {
		t.Fatalf("reloaded jobs = %+v", list)
	}
	if list[0].Status != "done" {
		t.Fatalf("reloaded status = %q, want done", list[0].Status)
	}
}
