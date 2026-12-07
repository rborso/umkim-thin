package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rborso/umkim-thin/internal/accountmail"
	"github.com/rborso/umkim-thin/internal/recovery"
	"github.com/rborso/umkim-thin/internal/recoveryhttp"
	"github.com/rborso/umkim-thin/internal/recoverywriter"
)

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if t := strings.TrimSpace(v); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// recoveryFrontCmd runs the public recovery pages. It holds only a read-only
// directory credential; password writes go to the internal writer socket.
func recoveryFrontCmd(args []string) error {
	fs := flag.NewFlagSet("recovery-front", flag.ContinueOnError)
	addr := fs.String("addr", ":8090", "listen address")
	urlPath := fs.String("path", "/recover", "URL path prefix")
	baseURL := fs.String("base-url", "", "public HTTPS URL ending in --path")
	lldapURL := fs.String("lldap-url", "http://127.0.0.1:17170", "LLDAP HTTP API")
	readUser := fs.String("lldap-user", "", "read-only directory account")
	readPassEnv := fs.String("lldap-password-env", "LLDAP_READ_PASSWORD", "env var with read-only password")
	group := fs.String("recovery-group", "recovery-users", "operator-managed recovery group")
	admins := fs.String("admin-names", "admin,localadmin", "comma-separated excluded admin identities")
	services := fs.String("service-names", "svc-bind", "comma-separated excluded service identities")
	statePath := fs.String("state", "/data/recovery.json", "recovery state file")
	smtpPath := fs.String("smtp", "/run/umkim-thin-mail/smtp.json", "operator SMTP settings")
	sinkDir := fs.String("sink", "", "TEST ONLY: write messages to this directory instead of sending")
	allowHTTP := fs.Bool("allow-http", false, "TEST ONLY: allow a loopback http:// base URL")
	socket := fs.String("writer-socket", "/run/umkim-thin-recovery/writer.sock", "internal writer socket")
	statusAddrFlag := fs.String("status-addr", "127.0.0.1:8091", "internal-only status listen address (no Ingress)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *baseURL == "" || *readUser == "" || os.Getenv(*readPassEnv) == "" {
		return fmt.Errorf("--base-url, --lldap-user and the read-only password env var are required")
	}
	var sender accountmail.Sender
	if *sinkDir != "" {
		sender = &accountmail.Sink{Dir: *sinkDir, From: "recovery@example.invalid"}
	} else {
		smtpCfg, err := accountmail.LoadFile(*smtpPath)
		if err != nil {
			return fmt.Errorf("SMTP must be configured before recovery can be enabled: %w", err)
		}
		s, err := smtpCfg.Sender()
		if err != nil {
			return err
		}
		sender = s
	}
	store, err := recovery.Open(*statePath)
	if err != nil {
		return err
	}
	directory := &recovery.LLDAPDirectory{BaseURL: *lldapURL, Username: *readUser, Password: os.Getenv(*readPassEnv)}
	svc := &recovery.Service{
		Store: store, Directory: directory,
		Policy: recovery.Policy{RecoveryGroup: *group, AdminNames: splitList(*admins), ServiceNames: splitList(*services)},
	}
	h, err := recoveryhttp.New(recoveryhttp.Config{
		BaseURL: *baseURL, Path: *urlPath, Sender: sender, Service: svc, Writer: *socket,
		Limiter: newRecoveryLimiter(), AllowHTTP: *allowHTTP,
	})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	h.Register(mux)
	// The status endpoint is served on a separate, internal-only listener. The
	// chart exposes it as a ClusterIP port with no Ingress, so it is reachable
	// only by the console pod in-cluster.
	statusMux := http.NewServeMux()
	recoveryhttp.RegisterStatus(statusMux, store)
	statusAddr := *statusAddrFlag
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	statusSrv := &http.Server{Addr: statusAddr, Handler: statusMux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		_ = statusSrv.Shutdown(shutdown)
	}()
	go func() {
		if err := statusSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Printf("recovery status listener stopped: %v\n", err)
		}
	}()
	fmt.Printf("recovery front listening on %s (%s)\n", *addr, *urlPath)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// recoveryWriterCmd runs the socket-only writer. It owns the password-manager
// credential and has no HTTP route or Kubernetes API token.
func recoveryWriterCmd(args []string) error {
	fs := flag.NewFlagSet("recovery-writer", flag.ContinueOnError)
	socket := fs.String("socket", "/run/umkim-thin-recovery/writer.sock", "Unix socket")
	statePath := fs.String("state", "/data/recovery.json", "recovery state file")
	lldapURL := fs.String("lldap-url", "http://127.0.0.1:17170", "LLDAP HTTP API")
	readUser := fs.String("lldap-user", "svc-recovery-read", "read-only directory account")
	readPassEnv := fs.String("lldap-password-env", "LLDAP_READ_PASSWORD", "env var with read-only password")
	managerUser := fs.String("manager-user", "", "dedicated password-manager identity")
	managerPassEnv := fs.String("manager-password-env", "LLDAP_WRITE_PASSWORD", "env var with manager password")
	helper := fs.String("helper", "/app/lldap_set_password", "LLDAP password helper")
	kubectl := fs.String("kubectl", "", "TEST ONLY: run the helper via this kubectl path with --kubeconfig")
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig for --kubectl")
	group := fs.String("recovery-group", "recovery-users", "operator-managed recovery group")
	timeoutSeconds := fs.Int("writer-timeout-seconds", 20, "internal writer call timeout")
	admins := fs.String("admin-names", "admin,localadmin", "comma-separated excluded admin identities")
	services := fs.String("service-names", "svc-bind", "comma-separated excluded service identities")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *managerUser == "" || os.Getenv(*managerPassEnv) == "" || os.Getenv(*readPassEnv) == "" {
		return fmt.Errorf("--manager-user and both directory password env vars are required")
	}
	store, err := recovery.Open(*statePath)
	if err != nil {
		return err
	}
	directory := &recovery.LLDAPDirectory{BaseURL: *lldapURL, Username: *readUser, Password: os.Getenv(*readPassEnv)}
	svc := &recovery.Service{
		Store: store, Directory: directory,
		Policy: recovery.Policy{RecoveryGroup: *group, AdminNames: splitList(*admins), ServiceNames: splitList(*services)},
	}
	w := &recovery.LLDAPWriter{
		BaseURL: *lldapURL, Username: *managerUser, Password: os.Getenv(*managerPassEnv), Helper: *helper,
	}
	if *kubectl != "" {
		// Test-only bridge: run the helper inside the directory pod.
		bin, kubeCfg := *kubectl, *kubeconfig
		w.Exec = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
			cmdArgs := []string{"--kubeconfig", kubeCfg, "-n", "identity", "exec", "-i", "deploy/lldap", "--", "env"}
			cmdArgs = append(cmdArgs, env...)
			cmdArgs = append(cmdArgs, name)
			cmdArgs = append(cmdArgs, args...)
			cmd := exec.CommandContext(ctx, bin, cmdArgs...)
			return cmd.CombinedOutput()
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &recoverywriter.Server{Socket: *socket, Service: svc, Writer: w, Timeout: time.Duration(*timeoutSeconds) * time.Second}
	fmt.Printf("recovery writer listening on %s\n", *socket)
	return srv.Serve(ctx)
}
