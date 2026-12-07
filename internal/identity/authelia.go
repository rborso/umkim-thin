package identity

import (
	"fmt"
	"sort"
	"strings"
)

// autheliaConfigPath is mounted by the identity chart. Using it explicitly
// (instead of X_AUTHELIA_CONFIG) makes the command independent of the entry
// wrapper.
const autheliaConfigPath = "/config/configuration.yml"

// totpUsernameScript prints one username per line for every enrolled device.
// It runs inside the Authelia pod so the encrypted secrets never leave it: the
// export is piped through grep/sed and only the labels are returned.
const totpUsernameScript = `set -e
u=$(authelia storage user totp export uri -c ` + autheliaConfigPath + ` 2>/dev/null)
printf '%s\n' "$u" | grep '^otpauth://' | sed -E 's#^otpauth://totp/[^:]+:([^?]+)[?].*#\1#'`

// TOTPUsers lists accounts with an enrolled TOTP device. Authelia has no
// non-destructive status command in 4.38; its URI export is the supported read
// path, and the in-pod filter keeps secrets out of the console.
func (d *Directory) TOTPUsers() ([]string, error) {
	out, err := d.kubectl("exec", "deploy/authelia", "--", "sh", "-c", totpUsernameScript)
	if err != nil {
		return nil, fmt.Errorf("reading TOTP state: %w", err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		name := strings.TrimSpace(line)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
	}
	users := make([]string, 0, len(seen))
	for name := range seen {
		users = append(users, name)
	}
	sort.Strings(users)
	return users, nil
}

// DeleteTOTP removes a user's enrolled device. A user without a device is not
// an error: reset is idempotent and the UI offers it for every account.
func (d *Directory) DeleteTOTP(username string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	out, err := d.kubectl("exec", "deploy/authelia", "--", "authelia", "storage", "user", "totp", "delete", username, "-c", autheliaConfigPath)
	if err == nil {
		return nil
	}
	// kubectl wraps the process error without its stderr; inspect the combined
	// output for the CLI's own message.
	if strings.Contains(strings.ToLower(out), "no totp configuration") {
		return nil
	}
	return fmt.Errorf("resetting the TOTP device for %q: %w", username, err)
}
