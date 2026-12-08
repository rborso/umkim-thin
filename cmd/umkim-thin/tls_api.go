package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
)

type tlsHostStatus struct {
	Host    string    `json:"host"`
	DNS     string    `json:"dns,omitempty"`
	HTTP    string    `json:"http,omitempty"`
	Issuer  string    `json:"issuer,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
	Error   string    `json:"error,omitempty"`
}

type tlsStatus struct {
	At        time.Time       `json:"at"`
	Mode      string          `json:"mode"`
	Vantage   string          `json:"vantage,omitempty"`
	ACMEEmail string          `json:"acmeEmail,omitempty"`
	Hosts     []tlsHostStatus `json:"hosts"`
}

func registerTLSAPI(mux *http.ServeMux, cfg app.Config) {
	var mu sync.Mutex
	var cached tlsStatus
	var at time.Time
	mux.HandleFunc("GET /api/tls", func(w http.ResponseWriter, r *http.Request) {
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
		out := collectTLS(cfg)
		mu.Lock()
		cached, at = out, out.At
		mu.Unlock()
		writeJSON(w, out)
	})
}

func collectTLS(cfg app.Config) tlsStatus {
	mode := "ACME (Traefik)"
	if cfg.ExternalProxy {
		mode = "external proxy (TLS terminates outside the cluster)"
	}
	out := tlsStatus{
		At:        time.Now(),
		Mode:      mode,
		Vantage:   "public 443 from the console pod",
		ACMEEmail: os.Getenv("UMKIM_THIN_ACME_EMAIL"),
		Hosts:     make([]tlsHostStatus, 0, 3),
	}
	if cfg.ExternalProxy {
		if addr := proxyTLSAddr(cfg); addr != "" {
			out.Vantage = "proxy " + addr
		}
	}
	for _, host := range diagHosts(cfg) {
		h := tlsHostStatus{Host: host}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(ctx, host)
		cancel()
		if err == nil && len(addrs) > 0 {
			h.DNS = addrs[0]
		} else {
			h.DNS = "unresolved"
		}
		h.HTTP = checkHTTP01(cfg, host)
		h.Issuer, h.Expires, h.Error = checkHostTLS(cfg, host)
		out.Hosts = append(out.Hosts, h)
	}
	return out
}

func proxyTLSAddr(cfg app.Config) string {
	if !cfg.ExternalProxy {
		return ""
	}
	return strings.TrimSpace(os.Getenv("UMKIM_THIN_EXTERNAL_PROXY_TLS_ADDR"))
}

func proxyHTTPAddr(cfg app.Config) string {
	if !cfg.ExternalProxy {
		return ""
	}
	return strings.TrimSpace(os.Getenv("UMKIM_THIN_EXTERNAL_PROXY_HTTP_ADDR"))
}

func checkHTTP01(cfg app.Config, host string) string {
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	target := "http://" + host + "/.well-known/acme-challenge/"
	if addr := proxyHTTPAddr(cfg); addr != "" {
		target = "http://" + addr + "/.well-known/acme-challenge/"
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return "check failed"
	}
	if proxyHTTPAddr(cfg) != "" {
		req.Host = host
	}
	resp, err := client.Do(req)
	if err != nil {
		return "unreachable"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	// Any HTTP answer from the proxy means the port/path is reachable. The
	// challenge file only exists during issuance, so 403/404 is normal here.
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return "reachable (" + resp.Status + ")"
	}
	return "unexpected " + resp.Status
}

func checkHostTLS(cfg app.Config, host string) (issuer string, expires time.Time, errText string) {
	address := net.JoinHostPort(host, "443")
	if addr := proxyTLSAddr(cfg); addr != "" {
		address = addr
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", address,
		&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err != nil {
		return "", time.Time{}, sanitizeTLSError(err)
	}
	defer conn.Close()
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return "", time.Time{}, "no certificate"
	}
	leaf := state.PeerCertificates[0]
	issuer = leaf.Issuer.CommonName
	if issuer == "" && len(leaf.Issuer.Organization) > 0 {
		issuer = leaf.Issuer.Organization[0]
	}
	return issuer, leaf.NotAfter, ""
}
