package accountmail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestSMTPConfig(t *testing.T) {
	for address, endpoint := range map[string]string{
		"submission://smtp.example.org":      "smtp.example.org:587",
		"submissions://smtp.example.org":     "smtp.example.org:465",
		"submission://smtp.example.org:2525": "smtp.example.org:2525",
	} {
		s, err := NewSMTP(Config{address, "sender@example.org", "sender", "credential"})
		if err != nil || s.endpoint != endpoint {
			t.Errorf("%s: endpoint = %v, error = %v", address, s, err)
		}
	}
	for _, address := range []string{
		"smtp://smtp.example.org", "submission://", "submission://smtp.example.org:",
		"submission://usr:secret@smtp.example.org", "submission://smtp.example.org:0",
		"submission://smtp.example.org/?secret", "submission://smtp.example.org#secret",
	} {
		if _, err := NewSMTP(Config{address, "sender@example.org", "sender", "credential"}); err == nil {
			t.Errorf("accepted invalid address %q", address)
		} else if strings.Contains(err.Error(), "secret") {
			t.Error("configuration error disclosed the URL's secret")
		}
	}
	for _, from := range []string{
		"sender@example.org\r\nBcc: other@example.org", "sender@example.org, other@example.org",
		"Display Name <sender@example.org>", "iñt@example.org",
	} {
		if _, err := NewSMTP(Config{"submission://smtp.example.org", from, "sender", "credential"}); err == nil {
			t.Errorf("accepted invalid sender %q", from)
		}
	}
}

func TestSMTPDelivery(t *testing.T) {
	// Reuse Go's test certificate, valid for 127.0.0.1, with a private root
	// pool. No external SMTP service or host trust changes are needed.
	https := httptest.NewTLSServer(http.NotFoundHandler())
	cert := https.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(https.Certificate())
	https.Close()
	for _, tc := range []struct {
		name        string
		implicitTLS bool
		noSTARTTLS  bool
		untrusted   bool
		rejectAuth  bool
		wantErr     string
	}{
		{name: "STARTTLS"},
		{name: "implicit TLS", implicitTLS: true},
		{name: "no STARTTLS", noSTARTTLS: true, wantErr: "did not advertise STARTTLS"},
		{name: "untrusted certificate", untrusted: true, wantErr: "TLS negotiation failed"},
		{name: "auth failure", rejectAuth: true, wantErr: "authentication failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				result <- smtpFixture(conn, cert, tc.implicitTLS, tc.noSTARTTLS, tc.untrusted, tc.rejectAuth)
			}()
			scheme := "submission://"
			if tc.implicitTLS {
				scheme = "submissions://"
			}
			s, err := NewSMTP(Config{scheme + listener.Addr().String(), "sender@example.org", "test-user", "never-disclose-me"})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.untrusted {
				s.tlsConfig.RootCAs = roots
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = s.Send(ctx, "reader@example.org", Message{"Account test", "You can receive mail.\r\n"})
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("Send: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) ||
				strings.Contains(err.Error(), "never-disclose-me") {
				t.Errorf("Send returned %v, want sanitized %q", err, tc.wantErr)
			}
			if err := <-result; err != nil {
				t.Errorf("SMTP fixture: %v", err)
			}
		})
	}
}

func smtpFixture(raw net.Conn, cert tls.Certificate, implicitTLS, noSTARTTLS, untrusted, rejectAuth bool) error {
	var wire net.Conn = raw
	serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if implicitTLS {
		wire = tls.Server(raw, serverTLS)
	}
	c := textproto.NewConn(wire)
	expect := func(prefix string) error {
		line, err := c.ReadLine()
		if err == nil && !strings.HasPrefix(line, prefix) {
			return fmt.Errorf("expected SMTP command %q", prefix)
		}
		return err
	}
	_ = c.PrintfLine("220 localhost SMTP test")
	if err := expect("EHLO "); err != nil {
		return err
	}
	if !implicitTLS {
		if noSTARTTLS {
			// Advertising AUTH in plaintext must not cause credentials to be sent.
			_ = c.PrintfLine("250 AUTH PLAIN")
			if _, err := c.ReadLine(); err == nil {
				return fmt.Errorf("client sent a command without STARTTLS")
			}
			return nil
		}
		_ = c.PrintfLine("250-localhost")
		_ = c.PrintfLine("250 STARTTLS")
		if err := expect("STARTTLS"); err != nil {
			return err
		}
		_ = c.PrintfLine("220 start TLS")
		tlsConn := tls.Server(raw, serverTLS)
		if err := tlsConn.Handshake(); err != nil {
			if untrusted {
				return nil
			}
			return err
		}
		if untrusted {
			return fmt.Errorf("client accepted an untrusted certificate")
		}
		c = textproto.NewConn(tlsConn)
		if err := expect("EHLO "); err != nil {
			return err
		}
	}
	_ = c.PrintfLine("250-localhost")
	_ = c.PrintfLine("250 AUTH PLAIN")
	if err := expect("AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00test-user\x00never-disclose-me"))); err != nil {
		return fmt.Errorf("client did not submit the expected credentials over TLS")
	}
	if rejectAuth {
		_ = c.PrintfLine("535 never-disclose-me")
		_ = expect("QUIT")
		_ = c.PrintfLine("221 bye")
		return nil
	}
	_ = c.PrintfLine("235 authenticated")
	if err := expect("MAIL FROM:<sender@example.org>"); err != nil {
		return err
	}
	_ = c.PrintfLine("250 accepted")
	if err := expect("RCPT TO:<reader@example.org>"); err != nil {
		return err
	}
	_ = c.PrintfLine("250 accepted")
	if err := expect("DATA"); err != nil {
		return err
	}
	_ = c.PrintfLine("354 send message")
	message, err := c.ReadDotBytes()
	if err != nil {
		return err
	}
	if !strings.Contains(string(message), "Subject: Account test\n") ||
		!strings.Contains(string(message), "\n\nYou can receive mail.") ||
		strings.Contains(string(message), "never-disclose-me") {
		return fmt.Errorf("message did not match the test template")
	}
	_ = c.PrintfLine("250 accepted")
	if err := expect("QUIT"); err != nil {
		return err
	}
	return c.PrintfLine("221 bye")
}
