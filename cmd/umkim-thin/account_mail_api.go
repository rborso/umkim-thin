package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/accountmail"
)

const consoleMailConfigPath = "/run/umkim-thin-mail/smtp.json"

var errMailNotConfigured = errors.New("SMTP is not configured")

type consoleMailConfig struct {
	Address       string `json:"address"`
	From          string `json:"from"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	TestRecipient string `json:"testRecipient"`
}

type consoleMailDelivery struct {
	sender    accountmail.Sender
	from      string
	to        string
	address   string
	transport string
	host      string
}

func loadConsoleMail(path string) (consoleMailDelivery, error) {
	const maxSize = 16 << 10
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return consoleMailDelivery{}, errMailNotConfigured
	}
	if err != nil {
		return consoleMailDelivery{}, fmt.Errorf("cannot read the SMTP configuration")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return consoleMailDelivery{}, fmt.Errorf("cannot read the SMTP configuration")
	}
	return parseConsoleMail(data)
}

// parseConsoleMail validates the documented smtp.json object. It never includes
// a value in an error.
func parseConsoleMail(data []byte) (consoleMailDelivery, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var cfg consoleMailConfig
	if err := d.Decode(&cfg); err != nil || d.Decode(new(any)) != io.EOF {
		return consoleMailDelivery{}, fmt.Errorf("SMTP configuration must be a single JSON object with the documented keys")
	}
	sender, err := accountmail.NewSMTP(accountmail.Config{
		Address: cfg.Address, From: cfg.From, Username: cfg.Username, Password: cfg.Password,
	})
	if err != nil {
		return consoleMailDelivery{}, err
	}
	if !accountmail.ValidMailbox(cfg.TestRecipient) {
		return consoleMailDelivery{}, fmt.Errorf("SMTP test recipient must be a single bare email address")
	}
	u, _ := url.Parse(cfg.Address)
	return consoleMailDelivery{
		sender: sender, from: cfg.From, to: cfg.TestRecipient,
		address: cfg.Address, transport: u.Scheme, host: u.Host,
	}, nil
}

// validateConsoleMail is the write path. Preserve the password exactly; trim
// only the fields where surrounding whitespace is not meaningful.
func validateConsoleMail(cfg consoleMailConfig) (consoleMailConfig, error) {
	cfg.Address = strings.TrimSpace(cfg.Address)
	cfg.From = strings.TrimSpace(cfg.From)
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.TestRecipient = strings.TrimSpace(cfg.TestRecipient)
	if _, err := accountmail.NewSMTP(accountmail.Config{
		Address: cfg.Address, From: cfg.From, Username: cfg.Username, Password: cfg.Password,
	}); err != nil {
		return cfg, err
	}
	if !accountmail.ValidMailbox(cfg.TestRecipient) {
		return cfg, fmt.Errorf("SMTP test recipient must be a single bare email address")
	}
	return cfg, nil
}

// mailSecretStore owns the one write path for SMTP settings. The Secret is the
// source of truth; the projected file is what the recovery front reads.
type mailSecretStore struct {
	kubectl    string
	kubeconfig string
	namespace  string
	name       string
}

func consoleNamespace() string {
	if v := strings.TrimSpace(os.Getenv("UMKIM_THIN_CONSOLE_NAMESPACE")); v != "" {
		return v
	}
	if raw, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			return v
		}
	}
	return "umkim-thin"
}

func (s *mailSecretStore) args(rest ...string) []string {
	if s.kubectl == "" {
		s.kubectl = "/usr/local/bin/kubectl"
	}
	args := make([]string, 0, len(rest)+4)
	if s.kubeconfig != "" {
		args = append(args, "--kubeconfig", s.kubeconfig)
	}
	args = append(args, "-n", s.namespace)
	return append(args, rest...)
}

func (s *mailSecretStore) run(stdin []byte, rest ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.kubectl, s.args(rest...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return string(out), fmt.Errorf("kubectl timed out")
		}
		return string(out), fmt.Errorf("kubectl failed")
	}
	return string(out), nil
}

func (s *mailSecretStore) write(cfg consoleMailConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	secret := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      s.name,
			"namespace": s.namespace,
		},
		"type":       "Opaque",
		"stringData": map[string]string{"smtp.json": string(raw)},
	}
	doc, err := json.Marshal(secret)
	if err != nil {
		return err
	}
	if _, err := s.run(doc, "apply", "-f", "-"); err != nil {
		// Do not include kubectl output: it can echo the manifest on failure.
		return fmt.Errorf("writing the SMTP Secret: %w", err)
	}
	return nil
}

func (s *mailSecretStore) remove() error {
	if _, err := s.run(nil, "delete", "secret", s.name, "--ignore-not-found"); err != nil {
		return fmt.Errorf("removing the SMTP Secret: %w", err)
	}
	return nil
}

func (s *mailSecretStore) load() (consoleMailDelivery, error) {
	out, err := s.run(nil, "get", "secret", s.name, "-o", `jsonpath={.data.smtp\.json}`)
	if err != nil {
		if strings.Contains(strings.ToLower(out), "notfound") || strings.Contains(strings.ToLower(out), "not found") {
			return consoleMailDelivery{}, errMailNotConfigured
		}
		return consoleMailDelivery{}, fmt.Errorf("cannot read the SMTP Secret")
	}
	raw := strings.TrimSpace(out)
	if raw == "" {
		return consoleMailDelivery{}, errMailNotConfigured
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return consoleMailDelivery{}, fmt.Errorf("cannot read the SMTP Secret")
	}
	return parseConsoleMail(data)
}

func sendAccountMailTest(ctx context.Context, sender accountmail.Sender, to string) error {
	host := mailTestHost()
	return sender.Send(ctx, to, accountmail.Message{
		Subject: "umkim-thin SMTP test [" + host + "]",
		Body:    "Installation host: " + host + "\r\n\r\nThis test verifies outbound mail. It does not enable account recovery.\r\n",
	})
}

// Prefer the installation's stable, public hostname to the transient pod name.
// The same helper also works for the standalone CLI, where HOME_HOST may be absent.
func mailTestHost() string {
	host := os.Getenv("UMKIM_THIN_HOME_HOST")
	if host == "" {
		host, _ = os.Hostname()
	}
	if host == "" || strings.IndexFunc(host, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '-')
	}) >= 0 {
		return "unknown"
	}
	return host
}

func registerAccountMail(mux *http.ServeMux, auth *consoleAuth, load func() (consoleMailDelivery, error), store *mailSecretStore) {
	var mu sync.Mutex
	var lastAttempt time.Time
	mux.HandleFunc("GET /api/email", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		delivery, err := load()
		switch {
		case errors.Is(err, errMailNotConfigured):
			writeJSON(w, map[string]any{"state": "not-configured"})
		case err != nil:
			writeJSON(w, map[string]any{"state": "misconfigured", "message": err.Error()})
		default:
			writeJSON(w, map[string]any{
				"state": "configured", "from": delivery.from, "testRecipient": delivery.to,
				"address": delivery.address, "transport": delivery.transport, "host": delivery.host,
			})
		}
	})
	if store != nil {
		mutating(mux, "POST /api/email", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			var cfg consoleMailConfig
			if err := dec.Decode(&cfg); err != nil || dec.Decode(new(any)) != io.EOF {
				http.Error(w, "invalid SMTP configuration", http.StatusBadRequest)
				return
			}
			cfg, err := validateConsoleMail(cfg)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := store.write(cfg); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			u, _ := url.Parse(cfg.Address)
			audit(r, auth, "smtp-configure", "", "host="+u.Host+" from="+cfg.From)
			writeJSON(w, map[string]any{
				"state": "configured", "from": cfg.From, "testRecipient": cfg.TestRecipient,
				"address": cfg.Address, "transport": u.Scheme, "host": u.Host,
			})
		})
		mutating(mux, "DELETE /api/email", func(w http.ResponseWriter, r *http.Request) {
			if err := store.remove(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			audit(r, auth, "smtp-remove", "", "")
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mutating(mux, "POST /api/email/test", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// In particular, never accept a sender, destination, credentials, or
		// SMTP endpoint from this request.
		if r.ContentLength != 0 {
			http.Error(w, "the SMTP test does not accept a request body", http.StatusBadRequest)
			return
		}
		delivery, err := load()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		mu.Lock()
		now := time.Now()
		if now.Sub(lastAttempt) < time.Minute {
			mu.Unlock()
			http.Error(w, "wait one minute between SMTP tests", http.StatusTooManyRequests)
			return
		}
		lastAttempt = now
		mu.Unlock()
		if err := sendAccountMailTest(r.Context(), delivery.sender, delivery.to); err != nil {
			audit(r, auth, "smtp-test", "", "failed")
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, auth, "smtp-test", "", "accepted")
		w.WriteHeader(http.StatusNoContent)
	})
}
