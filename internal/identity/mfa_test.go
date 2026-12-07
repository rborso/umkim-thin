package identity

import (
	"os"
	"strings"
	"testing"
)

func TestTOTPUsersParsesLabelsAndDeduplicates(t *testing.T) {
	script, argvFile, _ := fakeKubectl(t, `
printf '%s\n' "$*" > "$ARGV_FILE"
printf '%s\n' alice bob alice
`)
	d := New(Config{Kubectl: script, Kubeconfig: "/dev/null", Namespace: "identity"})
	users, err := d.TOTPUsers()
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0] != "alice" || users[1] != "bob" {
		t.Fatalf("users = %v; want [alice bob]", users)
	}
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	// The export runs inside the pod and is filtered there: the console must
	// never receive a secret.
	if !strings.Contains(string(argv), "export uri") ||
		!strings.Contains(string(argv), "grep") ||
		!strings.Contains(string(argv), "sed") {
		t.Fatalf("TOTP probe does not use the in-pod export filter: %s", argv)
	}
	if strings.Contains(string(argv), "secret=") {
		t.Fatalf("secret material reached the kubectl argv: %s", argv)
	}
}

func TestDeleteTOTPIsIdempotentAndUsesArgv(t *testing.T) {
	script, argvFile, _ := fakeKubectl(t, `
printf '%s\n' "$*" > "$ARGV_FILE"
if [ "$*" = "" ]; then exit 0; fi
case "$*" in
  *totp*delete*missing*) echo "Error: no TOTP configuration for user" >&2; exit 1;;
  *) exit 0;;
esac
`)
	d := New(Config{Kubectl: script, Kubeconfig: "/dev/null", Namespace: "identity"})
	if err := d.DeleteTOTP("missing"); err != nil {
		t.Fatalf("a missing device must be an idempotent success: %v", err)
	}
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argv), "delete missing") {
		t.Fatalf("delete argv = %s", argv)
	}
	if strings.Contains(string(argv), "sh -c") {
		t.Fatalf("delete must not run through a shell: %s", argv)
	}
	if err := d.DeleteTOTP("bad name"); err == nil {
		t.Fatal("an unsafe username was accepted")
	}
}

func TestValidateUsername(t *testing.T) {
	for _, ok := range []string{"alice", "ci-user.1", "a@b"} {
		if err := ValidateUsername(ok); err != nil {
			t.Errorf("%q should be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "a b", "a;b", "$(id)"} {
		if err := ValidateUsername(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
