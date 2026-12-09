package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	backups *backup.Manager, loadMail func() (consoleMailDelivery, error), diskAPI *storageAPI) {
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
		out := runDiagnostics(installer, cfg, backups, loadMail, diskAPI)
		mu.Lock()
		cached, at = out, out.At
		mu.Unlock()
		writeJSON(w, out)
	})
}

func runDiagnostics(installer *app.Installer, cfg app.Config, backups *backup.Manager,
	loadMail func() (consoleMailDelivery, error), diskAPI *storageAPI) diagResult {
	checks := make([]diagCheck, 0, 12)
	checks = append(checks, checkAPI(installer))
	checks = append(checks, checkDNS(cfg))
	checks = append(checks, checkTLS(cfg))
	checks = append(checks, checkMail(loadMail))
	checks = append(checks, checkStorage(installer))
	checks = append(checks, checkBackups(backups))
	checks = append(checks, checkIdentity(cfg))
	checks = append(checks, checkNodes(cfg))
	checks = append(checks, checkCPU(cfg))
	checks = append(checks, checkDisk(cfg, diskAPI))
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
	st := collectTLS(cfg)
	if len(st.Hosts) == 0 {
		return diagCheck{Name: "TLS", Status: "info", Detail: "no public host configured"}
	}
	var problems []string
	var okParts []string
	worst := 24 * time.Hour * 3650
	var worstHost string
	for _, h := range st.Hosts {
		if h.Error != "" {
			problems = append(problems, h.Host+": "+h.Error)
			continue
		}
		left := time.Until(h.Expires)
		if left < 14*24*time.Hour {
			problems = append(problems, h.Host+": expires in "+left.Round(time.Hour).String())
		}
		if left < worst {
			worst, worstHost = left, h.Host
		}
		okParts = append(okParts, h.Host+" ok ("+h.Issuer+")")
	}
	if len(problems) > 0 {
		detail := strings.Join(problems, "; ")
		if cfg.ExternalProxy && proxyTLSAddr(cfg) == "" {
			return diagCheck{Name: "TLS", Status: "info", Detail: detail,
				Hint: "The console is behind the external proxy and cannot validate the public path from inside. Set UMKIM_THIN_EXTERNAL_PROXY_TLS_ADDR to the proxy's TLS listener, or verify externally."}
		}
		return diagCheck{Name: "TLS", Status: "warn", Detail: detail,
			Hint: "Check the proxy certificate/HTTP-01 path or the default certificate."}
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
	pods := make([]identityPod, 0, len(body.Items))
	for _, p := range body.Items {
		pods = append(pods, identityPod{Name: p.Metadata.Name, Phase: p.Status.Phase})
	}
	running, completed, notReady := identitySummary(pods)
	if len(notReady) > 0 {
		return diagCheck{Name: "Identity", Status: "fail", Detail: strings.Join(notReady, ", ")}
	}
	detail := fmt.Sprintf("%d pod(s) running", running)
	if completed > 0 {
		detail += fmt.Sprintf(", %d completed job pod(s)", completed)
	}
	return diagCheck{Name: "Identity", Status: "ok", Detail: detail}
}

type identityPod struct {
	Name  string
	Phase string
}

// identitySummary separates long-running workloads from the identity stack's
// bootstrap/maintenance Jobs (bind account, group sync). Completed Jobs are
// healthy, not zero extra replicas.
func identitySummary(pods []identityPod) (running, completed int, notReady []string) {
	for _, p := range pods {
		switch p.Phase {
		case "Running":
			running++
		case "Succeeded":
			completed++
		default:
			notReady = append(notReady, p.Name+" ("+p.Phase+")")
		}
	}
	return running, completed, notReady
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

func checkCPU(cfg app.Config) diagCheck {
	usage, err := nodeUsageMap(cfg)
	if err != nil {
		return diagCheck{Name: "CPU and memory", Status: "info", Detail: "metrics-server not available",
			Hint: "k3s normally ships metrics-server; `kubectl top node` should work."}
	}
	nodes, _ := collectNodes(cfg)
	attachNodeUsage(nodes, usage)
	var fail, warn []string
	best := -1.0
	detail := ""
	for _, n := range nodes {
		if n.Usage == nil {
			continue
		}
		line := fmt.Sprintf("%s cpu %.0f%% mem %.0f%%", n.Name, n.Usage.CPUPercent, n.Usage.MemPercent)
		pct := math.Max(n.Usage.CPUPercent, n.Usage.MemPercent)
		if pct > best {
			best, detail = pct, line
		}
		if n.Usage.CPUPercent >= 90 || n.Usage.MemPercent >= 90 {
			fail = append(fail, line)
		} else if n.Usage.CPUPercent >= 80 || n.Usage.MemPercent >= 80 {
			warn = append(warn, line)
		}
	}
	if len(fail) > 0 {
		return diagCheck{Name: "CPU and memory", Status: "fail", Detail: strings.Join(fail, "; "),
			Hint: "A node is near its allocatable limit; check the pods under Overview and consider adding capacity."}
	}
	if len(warn) > 0 {
		return diagCheck{Name: "CPU and memory", Status: "warn", Detail: strings.Join(warn, "; "),
			Hint: "Above 80% of allocatable; watch for scheduling pressure."}
	}
	if detail == "" {
		return diagCheck{Name: "CPU and memory", Status: "info", Detail: "no node metrics"}
	}
	return diagCheck{Name: "CPU and memory", Status: "ok", Detail: "busiest " + detail}
}

func checkDisk(cfg app.Config, diskAPI *storageAPI) diagCheck {
	disks, source, errMsg := collectDiskUsage(cfg, diskAPI)
	if errMsg != "" {
		return diagCheck{Name: "Disk", Status: "info", Detail: errMsg}
	}
	var fail, warn []string
	worst := -1.0
	worstLine := ""
	for _, d := range disks {
		pct := 0.0
		if d.Size > 0 {
			pct = float64(d.Used) / float64(d.Size) * 100
		}
		name := d.Mountpoint
		if name == "" {
			name = d.Name
		}
		line := fmt.Sprintf("%s %.0f%% (%s of %s)", name, pct, formatBytes(d.Used), formatBytes(d.Size))
		if pct > worst {
			worst, worstLine = pct, line
		}
		if pct >= 95 {
			fail = append(fail, line)
		} else if pct >= 85 {
			warn = append(warn, line)
		}
	}
	if len(fail) > 0 {
		return diagCheck{Name: "Disk", Status: "fail", Detail: strings.Join(fail, "; "),
			Hint: "Free space before the next backup or image pull; a full disk evicts pods."}
	}
	if len(warn) > 0 {
		return diagCheck{Name: "Disk", Status: "warn", Detail: strings.Join(warn, "; "),
			Hint: "Above 85% used; prune backups/images or grow the volume."}
	}
	if worstLine == "" {
		return diagCheck{Name: "Disk", Status: "info", Detail: "no filesystem usage reported"}
	}
	return diagCheck{Name: "Disk", Status: "ok", Detail: "busiest " + worstLine + " (" + source + ")"}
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
	healthy := 0
	for _, v := range body.Items {
		if longhornAttention(v.Status.State, v.Status.Robustness) {
			unhealthy = append(unhealthy, fmt.Sprintf("%s (%s, %s)", v.Metadata.Name, v.Status.State, v.Status.Robustness))
		} else {
			healthy++
		}
	}
	if len(unhealthy) > 0 {
		return diagCheck{Name: "Longhorn", Status: "warn", Detail: strings.Join(unhealthy, ", "),
			Hint: "Open Longhorn and check replica rebuild/health before continuing."}
	}
	return diagCheck{Name: "Longhorn", Status: "ok", Detail: fmt.Sprintf("%d volume(s) healthy or detached", healthy)}
}
