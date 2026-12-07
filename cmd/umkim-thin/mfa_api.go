package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/identity"
)

// The MFA endpoints deliberately only touch the one group the identity chart
// challenges. The directory API is not a general-purpose RBAC editor.
func mfaGroup() string { return identity.MFARequiredGroup }

// setMFAEnforcement is the one place that moves a user between "required" and
// the deliberate opt-out marker. The reconcile loop respects the marker.
func setMFAEnforcement(dir *identity.Directory, user string, enforce bool) error {
	if enforce {
		if err := dir.AddUserToGroup(user, mfaGroup()); err != nil {
			return err
		}
		return dir.RemoveUserFromGroup(user, identity.MFAExcludedGroup)
	}
	// Add the opt-out marker first: the reconcile loop checks it, so a tick
	// between the two writes cannot re-add the user to the required group.
	if err := dir.AddUserToGroup(user, identity.MFAExcludedGroup); err != nil {
		return err
	}
	return dir.RemoveUserFromGroup(user, mfaGroup())
}

type mfaUserRow struct {
	Username string   `json:"username"`
	Groups   []string `json:"groups,omitempty"`
	Enforced bool     `json:"enforced"`
	Excluded bool     `json:"excluded"`
	TOTP     bool     `json:"totp"`
}

// mfaUsers joins directory membership (the enforcement switch) with Authelia's
// enrolled-device state. The device probe is best-effort: the group view still
// works when the identity pod is restarting.
func mfaUsers(dir *identity.Directory) (rows []mfaUserRow, probeError string) {
	users, err := dir.Users()
	if err != nil {
		return []mfaUserRow{}, err.Error()
	}
	enrolled, probeErr := dir.TOTPUsers()
	if probeErr != nil {
		probeError = probeErr.Error()
	}
	has := make(map[string]bool, len(enrolled))
	for _, u := range enrolled {
		has[u] = true
	}
	rows = make([]mfaUserRow, 0, len(users))
	for _, u := range users {
		row := mfaUserRow{Username: u.Username, Groups: u.Groups, TOTP: has[u.Username]}
		for _, g := range u.Groups {
			switch g {
			case mfaGroup():
				row.Enforced = true
			case identity.MFAExcludedGroup:
				row.Excluded = true
			}
		}
		rows = append(rows, row)
	}
	return rows, probeError
}

func registerMFAConsoleAPI(mux *http.ServeMux, dir *identity.Directory, in *app.Installer, auth *consoleAuth) {
	mux.HandleFunc("GET /api/identity/mfa", func(w http.ResponseWriter, r *http.Request) {
		mode, err := in.AutheliaMFA()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		users, probeErr := mfaUsers(dir)
		w.Header().Set("Cache-Control", "no-store")
		resp := map[string]any{
			"mode":          mode,
			"modes":         append([]string(nil), app.AutheliaMFAModes...),
			"requiredGroup": mfaGroup(),
			"users":         users,
		}
		if probeErr != "" {
			resp["probeError"] = probeErr
		}
		writeJSON(w, resp)
	})
	mutating(mux, "POST /api/identity/mfa", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		mode := app.NormalizeAutheliaMFA(req.Mode)
		if !app.AutheliaMFAValid(mode) {
			http.Error(w, "mode must be off, optional or required", http.StatusBadRequest)
			return
		}
		if err := in.SetAutheliaMFA(mode); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		audit(r, auth, "mfa-mode", "authelia", "mode="+mode)
		writeJSON(w, map[string]any{
			"mode":  mode,
			"modes": append([]string(nil), app.AutheliaMFAModes...),
		})
	})
	mux.HandleFunc("POST /api/directory/users/{name}/mfa", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := identity.ValidateUsername(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mode, err := in.AutheliaMFA()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if mode == app.DefaultAutheliaMFA {
			http.Error(w, "enable optional or required MFA before requiring it for an account", http.StatusConflict)
			return
		}
		// This must be a mutating request: it changes the directory.
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		if err := setMFAEnforcement(dir, name, true); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, auth, "mfa-require", name, "group="+mfaGroup())
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /api/directory/users/{name}/mfa", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := identity.ValidateUsername(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mode, err := in.AutheliaMFA()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if mode == "required" {
			http.Error(w, "MFA is required for everyone; change the mode first", http.StatusConflict)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		if err := setMFAEnforcement(dir, name, false); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, auth, "mfa-unrequire", name, "")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/directory/users/{name}/mfa/reset", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := identity.ValidateUsername(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		if err := dir.DeleteTOTP(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, auth, "mfa-reset", name, "")
		w.WriteHeader(http.StatusNoContent)
	})
}

// registerMFAHomeAPI is the user-facing opt-in. The home listener is already
// gated by Authelia and requires Remote-User, so the account is taken from the
// forwarded identity rather than a request field.
func registerMFAHomeAPI(mux *http.ServeMux, dir *identity.Directory, in *app.Installer) {
	mux.HandleFunc("GET /api/home/mfa", func(w http.ResponseWriter, r *http.Request) {
		mode, err := in.AutheliaMFA()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		user := strings.TrimSpace(r.Header.Get("Remote-User"))
		enforced, excluded := false, false
		if user != "" {
			if members, err := dir.GroupMembers(mfaGroup()); err == nil {
				enforced = members[user]
			}
			if members, err := dir.GroupMembers(identity.MFAExcludedGroup); err == nil {
				excluded = members[user]
			}
		}
		writeJSON(w, map[string]any{"mode": mode, "enforced": enforced, "excluded": excluded})
	})
	mux.HandleFunc("POST /api/home/mfa", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		user := strings.TrimSpace(r.Header.Get("Remote-User"))
		if user == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		mode, err := in.AutheliaMFA()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if mode == "required" {
			http.Error(w, "MFA is required for this installation", http.StatusConflict)
			return
		}
		if mode == app.DefaultAutheliaMFA {
			http.Error(w, "MFA is not enabled on this installation", http.StatusConflict)
			return
		}
		var req struct {
			Enable bool `json:"enable"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := setMFAEnforcement(dir, user, req.Enable); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		audit(r, nil, "mfa-optin", user, "enable="+boolString(req.Enable))
		writeJSON(w, map[string]any{
			"mode":     mode,
			"enforced": req.Enable,
			"next":     "Sign out and back in to activate the authenticator challenge; group changes apply at the next login.",
		})
	})
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// reconcileMFAEnrollment is the safety net for a user who enrolled directly in
// the portal's Settings page instead of using the home opt-in. Authelia cannot
// write an LDAP group, and there is no enrollment webhook, so the console polls
// the (secret-free) device list and adds the missing group membership. It is a
// no-op in off and required modes, where the group is not the switch.
func reconcileMFAEnrollment(dir *identity.Directory, in *app.Installer) error {
	mode, err := in.AutheliaMFA()
	if err != nil {
		return err
	}
	if mode != "optional" {
		return nil
	}
	users, err := dir.TOTPUsers()
	if err != nil {
		return err
	}
	if len(users) == 0 {
		return nil
	}
	members, err := dir.GroupMembers(mfaGroup())
	if err != nil {
		return err
	}
	excluded, err := dir.GroupMembers(identity.MFAExcludedGroup)
	if err != nil {
		return err
	}
	for _, user := range users {
		if members[user] || excluded[user] {
			continue
		}
		if err := dir.AddUserToGroup(user, mfaGroup()); err != nil {
			log.Printf("mfa reconcile: %s: %v", user, err)
			continue
		}
		log.Printf("mfa reconcile: enforced %q (enrolled in the portal)", user)
	}
	return nil
}

// reconcileMFAEnrollmentLoop runs the reconcile once at startup and then on a
// slow timer. A failed identity pod is retried on the next tick.
func reconcileMFAEnrollmentLoop(dir *identity.Directory, in *app.Installer) {
	if err := reconcileMFAEnrollment(dir, in); err != nil {
		log.Printf("mfa reconcile: %v", err)
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		if err := reconcileMFAEnrollment(dir, in); err != nil {
			log.Printf("mfa reconcile: %v", err)
		}
	}
}
