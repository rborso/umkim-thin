package recovery

// Public summary of recovery state for an operator-facing People page. It
// contains addresses only: never tokens, never password material. This is the
// one exception to "no network surface": the internal listener is cluster-only
// (no Ingress), has no credentials, and is meant for the console pod.

// Get exposes a record for the internal summary listener.
func (s *Store) Snapshot() map[string]Record {
	out := map[string]Record{}
	_ = s.view(func(st *state) error {
		for id, r := range st.Records {
			out[id] = r
		}
		return nil
	})
	return out
}
