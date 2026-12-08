package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/history"
)

// auditEntry is the persisted view of an audit line. Values are never stored:
// the detail string already excludes credentials by construction in every audit
// call about a secret.
type auditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	Action string    `json:"action"`
	App    string    `json:"app,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

const (
	auditRingSize  = 500
	auditMaxBytes  = 4 << 20 // 4 MiB per file
	auditKeepFiles = 4
)

var auditRing = struct {
	mu      sync.Mutex
	entries []auditEntry
}{}

// auditStore is the append-only JSONL trail on the console volume. It is set by
// registerAuditAPI; a nil store simply keeps the in-memory ring (tests and
// early setup).
var auditStore *history.Store

func recordAudit(user, action, app, detail string) {
	e := auditEntry{Time: time.Now(), User: user, Action: action, App: app, Detail: detail}
	auditRing.mu.Lock()
	auditRing.entries = append(auditRing.entries, e)
	if len(auditRing.entries) > auditRingSize {
		auditRing.entries = auditRing.entries[len(auditRing.entries)-auditRingSize:]
	}
	auditRing.mu.Unlock()
	if auditStore != nil {
		if err := auditStore.Append(e); err != nil {
			log.Printf("audit: cannot persist entry: %v", err)
		}
	}
}

func auditEntriesPage(limit, offset int) []auditEntry {
	if limit <= 0 || limit > auditRingSize {
		limit = auditRingSize
	}
	if offset < 0 {
		offset = 0
	}
	auditRing.mu.Lock()
	defer auditRing.mu.Unlock()
	n := len(auditRing.entries) - offset
	if n <= 0 {
		return []auditEntry{}
	}
	if n > limit {
		n = limit
	}
	out := make([]auditEntry, 0, n)
	// newest first; skip offset entries from the newest end.
	for i := len(auditRing.entries) - 1 - offset; i >= 0 && len(out) < limit; i-- {
		out = append(out, auditRing.entries[i])
	}
	return out
}

func auditEntries(limit int) []auditEntry { return auditEntriesPage(limit, 0) }

// auditAll returns the full persisted trail, oldest first, for the support
// bundle. It falls back to the ring when persistence is not configured.
func auditAll() []auditEntry {
	if auditStore != nil {
		raw, err := auditStore.ReadAll()
		if err == nil {
			out := make([]auditEntry, 0, len(raw))
			for _, r := range raw {
				var e auditEntry
				if json.Unmarshal(r, &e) == nil {
					out = append(out, e)
				}
			}
			return out
		}
	}
	auditRing.mu.Lock()
	defer auditRing.mu.Unlock()
	return append([]auditEntry(nil), auditRing.entries...)
}

// primeAuditRing loads the retained trail so a restarted console still shows
// the recent actions before the first new one.
func primeAuditRing(store *history.Store) {
	raw, err := store.Tail(auditRingSize)
	if err != nil {
		log.Printf("audit: cannot load history: %v", err)
		return
	}
	loaded := make([]auditEntry, 0, len(raw))
	for _, r := range raw {
		var e auditEntry
		if json.Unmarshal(r, &e) == nil {
			loaded = append(loaded, e)
		}
	}
	auditRing.mu.Lock()
	auditRing.entries = loaded
	auditRing.mu.Unlock()
}

func registerAuditAPI(mux *http.ServeMux, store *history.Store) {
	auditStore = store
	if store != nil {
		primeAuditRing(store)
	}
	mux.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				limit = n
			}
		}
		offset := 0
		if raw := r.URL.Query().Get("offset"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				offset = n
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, map[string]any{
			"entries":   auditEntriesPage(limit, offset),
			"size":      auditRingSize,
			"offset":    offset,
			"persisted": auditStore != nil,
		})
	})
}
