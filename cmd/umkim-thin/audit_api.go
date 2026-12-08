package main

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// auditEntry is the bounded in-memory view of the audit lines. Values are
// never stored: the detail string already excludes credentials by construction
// in every audit call about a secret.
type auditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	Action string    `json:"action"`
	App    string    `json:"app,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

const auditRingSize = 500

var auditRing = struct {
	mu      sync.Mutex
	entries []auditEntry
}{}

func recordAudit(user, action, app, detail string) {
	auditRing.mu.Lock()
	defer auditRing.mu.Unlock()
	auditRing.entries = append(auditRing.entries, auditEntry{
		Time: time.Now(), User: user, Action: action, App: app, Detail: detail,
	})
	if len(auditRing.entries) > auditRingSize {
		auditRing.entries = auditRing.entries[len(auditRing.entries)-auditRingSize:]
	}
}

func auditEntries(limit int) []auditEntry {
	if limit <= 0 || limit > auditRingSize {
		limit = auditRingSize
	}
	auditRing.mu.Lock()
	defer auditRing.mu.Unlock()
	n := len(auditRing.entries)
	if n > limit {
		n = limit
	}
	out := make([]auditEntry, 0, n)
	for i := len(auditRing.entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, auditRing.entries[i])
	}
	return out
}

func registerAuditAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				limit = n
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, map[string]any{
			"entries": auditEntries(limit),
			"size":    auditRingSize,
		})
	})
}
