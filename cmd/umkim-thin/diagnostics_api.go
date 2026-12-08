package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/backup"
)

type diagCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail | info
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

type diagResult struct {
	At     time.Time   `json:"at"`
	Checks []diagCheck `json:"checks"`
}

func registerDiagnostics(mux *http.ServeMux, installer *app.Installer, cfg app.Config,
	backups *backup.Manager, loadMail func() (consoleMailDelivery, error)) {
	var mu sync.Mutex
	var cached diagResult
	var at time.Time
	mux.HandleFunc("GET /api/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		refresh := r.URL.Query().Get("refresh") == "1"
		mu.Lock()
		if !refresh && !at.IsZero() && time.Since(at) < time.Minute {
			out := cached
			mu.Unlock()
			writeJSON(w, out)
			return
		}
		mu.Unlock()
		out := runDiagnostics(installer, cfg, backups, loadMail)
		mu.Lock()
		cached, at = out, out.At
		mu.Unlock()
		writeJSON(w, out)
	})
}

func runDiagnostics(installer *app.Installer, cfg app.Config, backups *backup.Manager,
	loadMail func() (consoleMailDelivery, error)) diagResult {
	checks := make([]diagCheck, 0, 10)
	checks = append(checks, checkAPI(installer))
	checks = append(checks, checkDNS(cfg))
	checks = append(checks, checkTLS(cfg))
	checks = append(checks, checkMail(loadMail))
	checks = append(checks, checkStorage(installer))
	checks = append(checks, checkBackups(backups))
	checks = append(checks, checkIdentity(cfg))
	checks = append(checks, checkNodes(cfg))
	checks = append(checks, checkLonghorn(cfg))
	return diagResult{At: time.Now(), Checks: checks}
}

func checkAPI(installer *app.Installer) diagCheck {
	if err := installer.Ready(); err != nil {
		return diagCheck{Name: "Kubernetes API", Status: "fail", Detail: err.Error(),
			Hint: "Check k3s and the console ServiceAccount token."}
	}
	return diagCheck{Name: "Kubernetes API", Status: "ok", Detail: "ready"}
}

func diagHosts(cfg app.Config) []string {
	hosts := []string{}
	add := func(h string) {
		h = strings.TrimSpace(h)
		if h != "" {
			hosts = append(hosts, h)
		}
	}
	add(cfg.PortalHost)
	add(envOr("UMKIM_THIN_CONSOLE_HOST", "console."+cfg.Zone))
	add(cfg.HomeHost)
	sort.Strings(hosts)
	return hosts
}

func checkDNS(cfg app.Config) diagCheck {
	hosts := diagHosts(cfg)
	if len(hosts) == 0 {
		return diagCheck{Name: "DNS", Status: "info", Detail: "no public host configured"}
	}
	var failed []string
	var detail []string
	for _, host := range hosts {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(ctx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			failed = append(failed, host)
			continue
		}
		detail = append(detail, host+" → "+addrs[0])
	}
	if len(failed) > 0 {
		return diagCheck{Name: "DNS", Status: "fail", Detail: "no address: " + strings.Join(failed, ", "),
			Hint: "Point the hostnames at the proxy/cluster and wait for DNS TTL."}
	}
	return diagCheck{Name: "DNS", Status: "ok", Detail: strings.Join(detail, "; ")}
}

func checkTLS(cfg app.Config) diagCheck {
	hosts := diagHosts(cfg)
	if len(hosts) == 0 {
		return diagCheck{Name: "TLS", Status: "info", Detail: "no public host configured"}
	}
	var problems []string
	var okParts []string
	worst := time.Duration(24 * time.Hour * 3650)
	var worstHost string
	for _, host := range hosts {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(host, "443"),
			&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
		if err != nil {
			problems = append(problems, host+": "+sanitizeTLSError(err))
			continue
		}
		state := conn.ConnectionState()
		_ = conn.Close()
		if len(state.PeerCertificates) == 0 {
			problems = append(problems, host+": no certificate")
			continue
		}
		leaf := state.PeerCertificates[0]
		left := time.Until(leaf.NotAfter)
		if left < 0 {
			problems = append(problems, host+": certificate expired")
			continue
		}
		if left < 14*24*time.Hour {
			problems = append(problems, fmt.Sprintf("%s: expires in %s", host, left.Round(time.Hour)))
		}
		if left < worst {
			worst, worstHost = left, host
		}
		okParts = append(okParts, fmt.Sprintf("%s ok (%s)", host, leaf.Subject.CommonName))
	}
	if len(problems) > 0 {
		return diagCheck{Name: "TLS", Status: "warn", Detail: strings.Join(problems, "; "),
			Hint: "Check Traefik ACME mode, port 80/HTTP-01 reachability, or the default certificate."}
	}
	detail := strings.Join(okParts, "; ")
	if worst < 30*24*time.Hour && worstHost != "" {
		detail += fmt.Sprintf(" · earliest expiry %s (%s)", worst.Round(time.Hour), worstHost)
	}
	return diagCheck{Name: "TLS", Status: "ok", Detail: detail}
}

func sanitizeTLSError(err error) string {
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	return msg
}

func checkMail(load func() (consoleMailDelivery, error)) diagCheck {
	d, err := load()
	switch {
	case errors.Is(err, errMailNotConfigured):
		return diagCheck{Name: "SMTP", Status: "warn", Detail: "not configured",
			Hint: "Configure SMTP under Email; recovery and test mail need it."}
	case err != nil:
		return diagCheck{Name: "SMTP", Status: "fail", Detail: err.Error(),
			Hint: "Check the umkim-thin-smtp Secret under Email."}
	default:
		return diagCheck{Name: "SMTP", Status: "ok", Detail: d.transport + " " + d.host + " · from " + d.from}
	}
}

func checkStorage(installer *app.Installer) diagCheck {
	classes, err := installer.StorageClasses()
	if err != nil {
		return diagCheck{Name: "Storage", Status: "fail", Detail: err.Error()}
	}
	if len(classes) == 0 {
		return diagCheck{Name: "Storage", Status: "warn", Detail: "no StorageClasses",
			Hint: "Install an app or add a StorageClass under Storage."}
	}
	names := make([]string, 0, len(classes))
	for _, c := range classes {
		names = append(names, c.Name)
	}
	return diagCheck{Name: "Storage", Status: "ok", Detail: strings.Join(names, ", ")}
}

func checkBackups(backups *backup.Manager) diagCheck {
	list, err := backups.List()
	if err != nil {
		return diagCheck{Name: "Backups", Status: "fail", Detail: err.Error()}
	}
	if len(list) == 0 {
		return diagCheck{Name: "Backups", Status: "warn", Detail: "no archives",
			Hint: "Take a backup on the Backups tab and copy it off the host."}
	}
	newest := list[0].Created
	age := time.Since(newest)
	status := "ok"
	hint := ""
	if age > 7*24*time.Hour {
		status = "warn"
		hint = "The newest archive is older than a week; schedule or take one now."
	}
	return diagCheck{Name: "Backups", Status: status,
		Detail: fmt.Sprintf("%d archive(s); newest %s ago (%s)", len(list), age.Round(time.Hour), newest.Format(time.RFC3339)),
		Hint:   hint}
}

func checkIdentity(cfg app.Config) diagCheck {
	out, err := kubectlText(cfg, 15*time.Second, "-n", cfg.IdentityNS, "get", "pods", "-o", "json")
	if err != nil {
		return diagCheck{Name: "Identity", Status: "fail", Detail: "cannot list identity pods"}
	}
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		return diagCheck{Name: "Identity", Status: "fail", Detail: "cannot parse identity pods"}
	}
	var notReady []string
	for _, p := range body.Items {
		if p.Status.Phase != "Running" && p.Status.Phase != "Succeeded" {
			notReady = append(notReady, p.Metadata.Name+" ("+p.Status.Phase+")")
		}
	}
	if len(notReady) > 0 {
		return diagCheck{Name: "Identity", Status: "fail", Detail: strings.Join(notReady, ", ")}
	}
	return diagCheck{Name: "Identity", Status: "ok", Detail: fmt.Sprintf("%d pod(s) running", len(body.Items))}
}

func checkNodes(cfg app.Config) diagCheck {
	out, err := kubectlText(cfg, 15*time.Second, "get", "nodes", "-o", "json")
	if err != nil {
		return diagCheck{Name: "Nodes", Status: "fail", Detail: "cannot list nodes"}
	}
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		return diagCheck{Name: "Nodes", Status: "fail", Detail: "cannot parse nodes"}
	}
	var notReady []string
	for _, n := range body.Items {
		ready := ""
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" {
				ready = c.Status
			}
		}
		if ready != "True" {
			notReady = append(notReady, n.Metadata.Name)
		}
	}
	if len(notReady) > 0 {
		return diagCheck{Name: "Nodes", Status: "fail", Detail: "not Ready: " + strings.Join(notReady, ", ")}
	}
	return diagCheck{Name: "Nodes", Status: "ok", Detail: fmt.Sprintf("%d node(s) Ready", len(body.Items))}
}

func checkLonghorn(cfg app.Config) diagCheck {
	out, err := kubectlText(cfg, 15*time.Second, "-n", "longhorn-system", "get", "volumes.longhorn.io", "-o", "json")
	if err != nil {
		return diagCheck{Name: "Longhorn", Status: "info", Detail: "not installed or not readable"}
	}
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				State      string `json:"state"`
				Robustness string `json:"robustness"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		return diagCheck{Name: "Longhorn", Status: "warn", Detail: "cannot parse volumes"}
	}
	var unhealthy []string
	for _, v := range body.Items {
		if v.Status.Robustness != "" && v.Status.Robustness != "healthy" {
			unhealthy = append(unhealthy, v.Metadata.Name+" ("+v.Status.Robustness+")")
		}
	}
	if len(unhealthy) > 0 {
		return diagCheck{Name: "Longhorn", Status: "warn", Detail: strings.Join(unhealthy, ", "),
			Hint: "Open Longhorn and check replica rebuild/health before continuing."}
	}
	return diagCheck{Name: "Longhorn", Status: "ok", Detail: fmt.Sprintf("%d volume(s) healthy", len(body.Items))}
}
