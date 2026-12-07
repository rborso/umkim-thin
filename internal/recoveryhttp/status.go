package recoveryhttp

import (
	"encoding/json"
	"net/http"

	"github.com/rborso/umkim-thin/internal/recovery"
)

// RegisterStatus exposes the recovery records for the operator-facing People
// page. It is served on the front container's *internal* port, which the chart
// publishes only as an extra ClusterIP Service port: there is no Ingress for it,
// so it is reachable only from inside the cluster. It has no authentication of
// its own and must never be routed publicly. It contains addresses only, never
// tokens or password material.
func RegisterStatus(mux *http.ServeMux, store *recovery.Store) {
	mux.HandleFunc("GET /internal/recovery/records", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")
		_ = json.NewEncoder(w).Encode(map[string]any{"records": store.Snapshot()})
	})
}
