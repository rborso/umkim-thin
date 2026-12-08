package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/catalog"
)

// registerAppOps adds read-only logs/events and the restart action. Every
// operation is scoped to a catalog app's installed namespace and to a workload
// that appears in that release's Status, so an operator cannot name an arbitrary
// pod or namespace.
func registerAppOps(mux *http.ServeMux, installer *app.Installer, cat *catalog.Store, cfg app.Config, auth *consoleAuth) {
	resolve := func(name string) (catalog.Entry, app.Status, error) {
		entry, ok := cat.Entry(name)
		if !ok {
			return catalog.Entry{}, app.Status{}, fmt.Errorf("no catalog entry named %s", name)
		}
		installed, err := installer.List()
		if err != nil {
			return entry, app.Status{}, err
		}
		found := false
		for _, a := range installed {
			if a.Name == name {
				found = true
				break
			}
		}
		if !found {
			return entry, app.Status{}, fmt.Errorf("%s is not installed", name)
		}
		st, err := installer.Status(name, &entry)
		return entry, st, err
	}
	mux.HandleFunc("GET /api/apps/{name}/logs", func(w http.ResponseWriter, r *http.Request) {
		_, st, err := resolve(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		kind, name, err := chooseComponent(r.URL.Query().Get("component"), st)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tail, err := parseTail(r.URL.Query().Get("tail"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := kubectlText(cfg, 30*time.Second, "-n", st.Namespace, "logs", componentRef(kind, name),
			"--tail", strconv.Itoa(tail), "--timestamps=false")
		if err != nil {
			http.Error(w, "logs unavailable: "+err.Error(), http.StatusBadGateway)
			return
		}
		const maxLog = 1 << 20
		if len(out) > maxLog {
			out = out[:maxLog] + "\n… log truncated by the console\n"
		}
		writeJSON(w, map[string]any{"component": kind + "/" + name, "log": out, "tail": tail})
	})
	mux.HandleFunc("GET /api/apps/{name}/events", func(w http.ResponseWriter, r *http.Request) {
		_, st, err := resolve(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		out, err := kubectlText(cfg, 20*time.Second, "-n", st.Namespace, "get", "events",
			"--sort-by=.lastTimestamp", "-o", "json")
		if err != nil {
			http.Error(w, "events unavailable: "+err.Error(), http.StatusBadGateway)
			return
		}
		var body struct {
			Items []struct {
				Type           string `json:"type"`
				Reason         string `json:"reason"`
				Message        string `json:"message"`
				Count          int    `json:"count"`
				LastTimestamp  string `json:"lastTimestamp"`
				EventTime      string `json:"eventTime"`
				InvolvedObject struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"involvedObject"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(out), &body); err != nil {
			http.Error(w, "cannot parse events", http.StatusBadGateway)
			return
		}
		sort.SliceStable(body.Items, func(i, j int) bool {
			return eventTime(body.Items[i].LastTimestamp, body.Items[i].EventTime).
				Before(eventTime(body.Items[j].LastTimestamp, body.Items[j].EventTime))
		})
		start := 0
		if len(body.Items) > 50 {
			start = len(body.Items) - 50
		}
		items := body.Items[start:]
		events := make([]map[string]any, 0, len(items))
		for i := len(items) - 1; i >= 0; i-- {
			e := items[i]
			events = append(events, map[string]any{
				"type": e.Type, "reason": e.Reason, "message": e.Message, "count": e.Count,
				"object": e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name,
				"time":   eventTime(e.LastTimestamp, e.EventTime).Format(time.RFC3339),
			})
		}
		writeJSON(w, map[string]any{"namespace": st.Namespace, "events": events})
	})
	mutating(mux, "POST /api/apps/{name}/restart", func(w http.ResponseWriter, r *http.Request) {
		_, st, err := resolve(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var req struct {
			Component string `json:"component"`
			Confirm   bool   `json:"confirm"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Confirm {
			http.Error(w, "confirm the restart", http.StatusBadRequest)
			return
		}
		kind, name, err := chooseComponent(req.Component, st)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch kind {
		case "Deployment", "StatefulSet", "DaemonSet":
		default:
			http.Error(w, "only Deployment, StatefulSet and DaemonSet can be restarted", http.StatusBadRequest)
			return
		}
		if _, err := kubectlText(cfg, 30*time.Second, "-n", st.Namespace, "rollout", "restart", componentRef(kind, name)); err != nil {
			http.Error(w, "restart failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, auth, "app-restart", r.PathValue("name"), kind+"/"+name)
		writeJSON(w, map[string]any{"ok": true, "component": kind + "/" + name})
	})
}

func chooseComponent(requested string, st app.Status) (kind, name string, err error) {
	for _, c := range st.Components {
		ref := c.Kind + "/" + c.Name
		if requested == "" && (c.Kind == "Deployment" || c.Kind == "StatefulSet") {
			return c.Kind, c.Name, nil
		}
		if requested == ref {
			return c.Kind, c.Name, nil
		}
	}
	if requested == "" {
		return "", "", fmt.Errorf("this app has no Deployment or StatefulSet to target")
	}
	return "", "", fmt.Errorf("unknown component %q for this release", requested)
}

func componentRef(kind, name string) string {
	switch kind {
	case "Deployment":
		return "deploy/" + name
	case "StatefulSet":
		return "sts/" + name
	case "DaemonSet":
		return "ds/" + name
	case "Job":
		return "job/" + name
	default:
		return name
	}
}

func parseTail(raw string) (int, error) {
	if raw == "" {
		return 200, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 2000 {
		return 0, fmt.Errorf("tail must be between 1 and 2000")
	}
	return n, nil
}

func eventTime(last, event string) time.Time {
	for _, s := range []string{last, event} {
		if s == "" || s == "null" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func kubectlText(cfg app.Config, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	argv := make([]string, 0, len(args)+3)
	if cfg.Kubeconfig != "" {
		argv = append(argv, "--kubeconfig", cfg.Kubeconfig)
	}
	argv = append(argv, args...)
	out, err := exec.CommandContext(ctx, cfg.Kubectl, argv...).CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return string(out), fmt.Errorf("kubectl timed out")
		}
		return string(out), fmt.Errorf("kubectl failed")
	}
	return string(out), nil
}
