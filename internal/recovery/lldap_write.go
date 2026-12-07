package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

// LLDAPWriter changes a person's password through LLDAP's own helper binary.
// It owns a dedicated password-manager credential and must run only in the
// internal writer workload, never in the public front end.
//
// LLDAP's password-manager permission is directory-wide for non-admin users:
// this layer cannot narrow it, so the caller must have already enforced
// eligibility (verified recovery group; not admin/service; valid ticket).
//
// The helper (`/app/lldap_set_password`) ships only in the LLDAP image. The
// writer therefore runs either inside a pod that has that helper, or (for a
// node-local test) via a wrapper that execs it where it lives. Put that wrapper
// in Helper and leave Exec empty.
type LLDAPWriter struct {
	BaseURL  string // e.g. http://127.0.0.1:17170 (in-pod) or a forwarded port
	Username string // dedicated password-manager identity
	Password string // its credential
	Helper   string // helper path or wrapper script; default /app/lldap_set_password
	Timeout  time.Duration
	// Exec, when non-nil, runs the helper in its native environment (for
	// example `kubectl exec` on the directory pod). Its args are Helper plus the
	// helper's arguments. SetPassword supplies LLDAP_USER_PASSWORD in Command.Env.
	Exec func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
}

func (w *LLDAPWriter) SetPassword(ctx context.Context, username, password string) error {
	if !validUsername(username) || !validNewPassword(password) {
		return errors.New("invalid password change request")
	}
	helper := w.Helper
	if helper == "" {
		helper = "/app/lldap_set_password"
	}
	if w.Timeout <= 0 {
		w.Timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	args := []string{
		"--base-url", w.BaseURL,
		"--admin-username", w.Username,
		"--admin-password", w.Password,
		"--username", username,
	}
	env := []string{"LLDAP_USER_PASSWORD=" + password}
	var out []byte
	var err error
	if w.Exec != nil {
		out, err = w.Exec(ctx, env, helper, args...)
	} else {
		cmd := exec.CommandContext(ctx, helper, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err = cmd.CombinedOutput()
	}
	if err != nil {
		// Never surface helper output: it can contain the credential or a
		// provider response.
		_ = out
		return fmt.Errorf("directory refused the password change")
	}
	return nil
}

func validNewPassword(s string) bool {
	return len(s) >= 8 && len(s) <= 128 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validUsername(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') &&
			!(r >= '0' && r <= '9') && r != '-' && r != '_' && r != '.' && r != '@' {
			return false
		}
	}
	return true
}
