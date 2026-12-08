package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rborso/umkim-thin/internal/accountmail"
)

type fakeAccountMailer struct {
	calls   int
	to      string
	message accountmail.Message
}

func (f *fakeAccountMailer) Send(_ context.Context, to string, message accountmail.Message) error {
	f.calls++
	f.to = to
	f.message = message
	return nil
}

func TestAccountMailIdentifiesInstallation(t *testing.T) {
	t.Setenv("UMKIM_THIN_HOME_HOST", "home.single.example.org")
	fake := &fakeAccountMailer{}
	if err := sendAccountMailTest(context.Background(), fake, "reader@example.org"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.message.Subject, "home.single.example.org") ||
		!strings.Contains(fake.message.Body, "home.single.example.org") {
		t.Fatalf("message does not identify installation: %+v", fake.message)
	}
	t.Setenv("UMKIM_THIN_HOME_HOST", "bad\r\nBcc: other@example.org")
	if got := mailTestHost(); got != "unknown" {
		t.Fatalf("unsafe hostname = %q", got)
	}
}

func TestLoadConsoleMail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smtp.json")
	if _, err := loadConsoleMail(path); !errors.Is(err, errMailNotConfigured) {
		t.Fatalf("missing config = %v", err)
	}
	valid := `{"address":"submission://smtp.example.org:587","from":"sender@example.org","username":"secret-user","password":"secret-password","testRecipient":"reader@example.org"}`
	for _, invalid := range []string{
		`{"smtpPasswordSecret":"secret-password"}`,
		`{"address":"submission://secret-user:secret-password@smtp.example.org"}`,
		valid + `{}`,
		strings.Replace(valid, `"reader@example.org"`, `"reader@example.org\nBcc: other@example.org"`, 1),
		strings.Repeat("x", 17<<10),
	} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConsoleMail(path); err == nil || strings.Contains(err.Error(), "secret-") {
			t.Fatalf("wanted sanitized configuration error, got %v", err)
		}
	}
	if err := os.WriteFile(path, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := loadConsoleMail(path)
	if err != nil || out.sender == nil || out.to != "reader@example.org" || out.from != "sender@example.org" {
		t.Fatalf("valid configuration did not load: %v", err)
	}
}

func TestAccountMailRoutes(t *testing.T) {
	auth := &consoleAuth{key: []byte("console-test-key")}
	mux := http.NewServeMux()
	fake := &fakeAccountMailer{}
	loaded := false
	registerAccountMail(mux, auth, func() (consoleMailDelivery, error) {
		if !loaded {
			return consoleMailDelivery{}, errMailNotConfigured
		}
		return consoleMailDelivery{sender: fake, from: "sender@example.org", to: "alice@example.org"}, nil
	}, nil)
	handler := auth.requireAuth(mux)
	request := func(method, path, body, origin string, admin bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://console.example.org"+path, strings.NewReader(body))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if admin {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: auth.sign("admin", time.Now().Add(time.Hour).Unix())})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/api/email"
		if method == http.MethodPost {
			path += "/test"
		}
		if got := request(method, path, "", "", false).Code; got != http.StatusUnauthorized {
			t.Fatalf("%s without a session = %d", method, got)
		}
	}
	if got := request("GET", "/api/email", "", "", true); got.Code != 200 || !strings.Contains(got.Body.String(), "not-configured") {
		t.Fatalf("unconfigured status = %d %q", got.Code, got.Body.String())
	}
	if code := request("POST", "/api/email/test", "", "", true).Code; code != http.StatusConflict {
		t.Fatalf("unconfigured send = %d", code)
	}
	loaded = true
	if got := request("GET", "/api/email", "", "", true); got.Code != 200 || !strings.Contains(got.Body.String(), "alice@example.org") || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("configured status = %d %q", got.Code, got.Body.String())
	}
	if code := request("POST", "/api/email/test", "", "https://other.example.org", true).Code; code != http.StatusForbidden {
		t.Fatalf("cross-origin send = %d", code)
	}
	if code := request("POST", "/api/email/test", `{"to":"other@example.org"}`, "", true).Code; code != http.StatusBadRequest {
		t.Fatalf("caller-chosen recipient = %d", code)
	}
	if code := request("POST", "/api/email/test?to=other@example.org", "", "https://console.example.org", true).Code; code != http.StatusNoContent {
		t.Fatalf("configured send = %d", code)
	}
	if code := request("POST", "/api/email/test", "", "", true).Code; code != http.StatusTooManyRequests {
		t.Fatalf("repeated send = %d", code)
	}
	if fake.calls != 1 || fake.to != "alice@example.org" {
		t.Fatalf("send count = %d, recipient = %q", fake.calls, fake.to)
	}
}

func validConsoleMail() consoleMailConfig {
	return consoleMailConfig{
		Address:       "submission://smtp.example.org:587",
		From:          "sender@example.org",
		Username:      "smtp-user",
		Password:      "smtp-pass",
		TestRecipient: "reader@example.org",
	}
}

func TestValidateConsoleMail(t *testing.T) {
	cfg, err := validateConsoleMail(validConsoleMail())
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if cfg.Username != "smtp-user" || cfg.Password != "smtp-pass" {
		t.Fatalf("credentials changed: %+v", cfg)
	}
	for name, mutate := range map[string]func(*consoleMailConfig){
		"credentials in URL":  func(c *consoleMailConfig) { c.Address = "submission://user:pass@smtp.example.org:587" },
		"plain smtp":          func(c *consoleMailConfig) { c.Address = "smtp://smtp.example.org:587" },
		"display-name sender": func(c *consoleMailConfig) { c.From = "Sender <sender@example.org>" },
		"two recipients":      func(c *consoleMailConfig) { c.TestRecipient = "a@example.org,b@example.org" },
		"empty username":      func(c *consoleMailConfig) { c.Username = " " },
		"control password":    func(c *consoleMailConfig) { c.Password = "a\nb" },
	} {
		c := validConsoleMail()
		mutate(&c)
		if _, err := validateConsoleMail(c); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func fakeMailKubectl(t *testing.T, body string) (script, argvFile, stdinFile string) {
	t.Helper()
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	stdinFile = filepath.Join(dir, "stdin")
	script = filepath.Join(dir, "kubectl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGV_FILE", argvFile)
	t.Setenv("STDIN_FILE", stdinFile)
	return script, argvFile, stdinFile
}

func TestMailSecretStoreWriteUsesStdinAndLoad(t *testing.T) {
	cfg := validConsoleMail()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	script, argvFile, stdinFile := fakeMailKubectl(t, `
printf '%s\n' "$*" > "$ARGV_FILE"
case "$*" in
  *" get "*) printf '%s' "`+encoded+`";;
  *) cat > "$STDIN_FILE";;
esac
`)
	store := &mailSecretStore{
		kubectl: script, kubeconfig: "/dev/null", namespace: "umkim-thin", name: "umkim-thin-smtp",
	}
	if err := store.write(cfg); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argv), cfg.Password) || strings.Contains(string(argv), cfg.Username) {
		t.Fatalf("credential in kubectl argv: %s", argv)
	}
	if !strings.Contains(string(argv), "apply -f -") {
		t.Fatalf("apply argv = %s", argv)
	}
	stdin, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdin), "smtp.json") ||
		!strings.Contains(string(stdin), cfg.Address) ||
		!strings.Contains(string(stdin), cfg.Password) {
		t.Fatal("the Secret payload is incomplete")
	}
	delivery, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	if delivery.from != cfg.From || delivery.to != cfg.TestRecipient || delivery.address != cfg.Address {
		t.Fatalf("loaded delivery = %+v", delivery)
	}
}

func TestAccountMailConfigureAPI(t *testing.T) {
	auth := &consoleAuth{key: []byte("console-test-key")}
	script, argvFile, _ := fakeMailKubectl(t, `
printf '%s\n' "$*" > "$ARGV_FILE"
case "$*" in
  *" delete "*) exit 0;;
  *) cat > /dev/null;;
esac
`)
	store := &mailSecretStore{
		kubectl: script, kubeconfig: "/dev/null", namespace: "umkim-thin", name: "umkim-thin-smtp",
	}
	mux := http.NewServeMux()
	registerAccountMail(mux, auth, func() (consoleMailDelivery, error) {
		return consoleMailDelivery{}, errMailNotConfigured
	}, store)
	handler := auth.requireAuth(mux)
	body := `{"address":"submission://smtp.example.org:587","from":"sender@example.org","username":"smtp-user","password":"smtp-pass","testRecipient":"reader@example.org"}`
	call := func(method, origin, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://console.example.org/api/email", strings.NewReader(body))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: auth.sign("admin", time.Now().Add(time.Hour).Unix())})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if code := call("POST", "https://other.example.org", body).Code; code != http.StatusForbidden {
		t.Fatalf("cross-origin configure = %d", code)
	}
	w := call("POST", "https://console.example.org", body)
	if w.Code != http.StatusOK {
		t.Fatalf("configure = %d %s", w.Code, w.Body.String())
	}
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argv), "smtp-pass") {
		t.Fatal("password reached the kubectl argv")
	}
	if code := call("DELETE", "https://console.example.org", "").Code; code != http.StatusNoContent {
		t.Fatalf("remove = %d", code)
	}
}
