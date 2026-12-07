package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/identity"
)

// recoveryRecordsURL points at the recovery pod's internal-only status port.
// It is empty when recovery is not installed, which the API reports as
// "recovery not enabled" rather than an error.
func recoveryRecordsURL() string {
	return strings.TrimSpace(envOr("UMKIM_THIN_RECOVERY_STATUS_URL", ""))
}

type recoveryRecord struct {
	Address    string    `json:"address"`
	Verified   bool      `json:"verified"`
	Generation uint64    `json:"generation"`
	Updated    time.Time `json:"updated"`
}

func fetchRecoveryRecords(r *http.Request) (map[string]recoveryRecord, error) {
	url := recoveryRecordsURL()
	if url == "" {
		return nil, errRecoveryDisabled
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("recovery service unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("recovery service unavailable")
	}
	var body struct {
		Records map[string]recoveryRecord `json:"records"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	if err := dec.Decode(&body); err != nil {
		return nil, fmt.Errorf("invalid recovery response")
	}
	return body.Records, nil
}

var errRecoveryDisabled = errors.New("recovery not enabled")

// joinPeople pairs directory accounts with recovery records by stable UUID.
// It is pure so the join is testable without a cluster.
func joinPeople(users []identity.User, records map[string]recoveryRecord, disabled bool) []peopleRow {
	rows := make([]peopleRow, 0, len(users))
	for _, u := range users {
		row := peopleRow{User: u}
		switch rec, ok := records[u.ID]; {
		case disabled:
			row.RecoveryStatus = "disabled"
		case !ok:
			row.RecoveryStatus = "none"
		case rec.Verified:
			row.RecoveryStatus = "verified"
			row.RecoveryEmail = rec.Address
		default:
			row.RecoveryStatus = "unverified"
			row.RecoveryEmail = rec.Address
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Username < rows[j].Username })
	return rows
}

// peopleRow is one account plus its recovery state for the People page.
type peopleRow struct {
	identity.User
	RecoveryStatus string `json:"recoveryStatus"`
}

// peopleHandler lists directory accounts ineligible-or-not, joined with the
// recovery records by the directory's stable UUID. It never returns tokens.
func peopleHandler(dir *identity.Directory) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		users, err := dir.Users()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		records, err := fetchRecoveryRecords(r)
		if err != nil && !errors.Is(err, errRecoveryDisabled) {
			// Show the directory anyway; recovery state is the part that failed.
			records = nil
		}
		rows := joinPeople(users, records, errors.Is(err, errRecoveryDisabled))
		writeJSON(w, map[string]any{
			"users":    rows,
			"recovery": !errors.Is(err, errRecoveryDisabled),
		})
	}
}
