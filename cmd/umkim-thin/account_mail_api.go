package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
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
	sender accountmail.Sender
	from   string
	to     string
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
	return consoleMailDelivery{sender: sender, from: cfg.From, to: cfg.TestRecipient}, nil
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

func registerAccountMail(mux *http.ServeMux, auth *consoleAuth, load func() (consoleMailDelivery, error)) {
	var mu sync.Mutex
	var lastAttempt time.Time
	mux.HandleFunc("GET /api/email", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		delivery, err := load()
		switch {
		case errors.Is(err, errMailNotConfigured):
			writeJSON(w, map[string]string{"state": "not-configured"})
		case err != nil:
			writeJSON(w, map[string]string{"state": "misconfigured", "message": err.Error()})
		default:
			writeJSON(w, map[string]string{"state": "configured", "from": delivery.from, "testRecipient": delivery.to})
		}
	})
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
