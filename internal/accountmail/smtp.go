// Package accountmail delivers account messages through an authenticated SMTP
// submission server. It never falls back to plaintext or exposes server replies.
package accountmail

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const sendTimeout = 15 * time.Second

type Config struct {
	Address  string
	From     string
	Username string
	Password string
}

type Message struct {
	Subject string
	Body    string
}

type Sender interface {
	Send(ctx context.Context, to string, message Message) error
}

type SMTP struct {
	host, endpoint, from string
	username, password   string
	implicitTLS          bool
	tlsConfig            *tls.Config
}

func NewSMTP(cfg Config) (*SMTP, error) {
	u, err := url.Parse(cfg.Address)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.HasSuffix(cfg.Address, "#") {
		return nil, fmt.Errorf("SMTP address must be submission://host[:port] or submissions://host[:port]")
	}
	port := u.Port()
	switch u.Scheme {
	case "submission":
		if port == "" {
			port = "587"
		}
	case "submissions":
		if port == "" {
			port = "465"
		}
	default:
		return nil, fmt.Errorf("SMTP scheme must be submission (STARTTLS) or submissions (implicit TLS)")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("invalid SMTP port")
	}
	if !ValidMailbox(cfg.From) {
		return nil, fmt.Errorf("SMTP sender must be a single bare email address")
	}
	if !validCredential(cfg.Username) || !validCredential(cfg.Password) {
		return nil, fmt.Errorf("SMTP requires a username and password without control characters")
	}
	host := u.Hostname()
	return &SMTP{
		host: host, endpoint: net.JoinHostPort(host, port), from: cfg.From,
		username: cfg.Username, password: cfg.Password, implicitTLS: u.Scheme == "submissions",
		tlsConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
	}, nil
}

func validCredential(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 4096 && strings.IndexFunc(s, unicode.IsControl) < 0
}

// ValidMailbox deliberately does not support SMTPUTF8 or display names. The
// same validated value can then be used in both the envelope and headers.
func ValidMailbox(s string) bool {
	if len(s) > 254 || strings.IndexFunc(s, func(r rune) bool {
		return r < '!' || r > '~' || strings.ContainsRune("<>,", r)
	}) >= 0 {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

func (s *SMTP) Send(ctx context.Context, to string, message Message) error {
	if !ValidMailbox(to) {
		return fmt.Errorf("SMTP recipient must be a single bare email address")
	}
	if message.Subject == "" || len(message.Subject) > 200 ||
		strings.IndexFunc(message.Subject, unicode.IsControl) >= 0 || len(message.Body) > 64*1024 {
		return fmt.Errorf("invalid SMTP message")
	}
	var data bytes.Buffer
	fmt.Fprintf(&data, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\n", s.from, to,
		mime.QEncoding.Encode("UTF-8", message.Subject), time.Now().Format(time.RFC1123Z))
	data.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	body := quotedprintable.NewWriter(&data)
	_, _ = body.Write([]byte(message.Body)) // bytes.Buffer writes cannot fail.
	_ = body.Close()

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.endpoint)
	if err != nil {
		return fmt.Errorf("SMTP connection failed")
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("SMTP connection failed")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var wire net.Conn = conn
	if s.implicitTLS {
		tlsConn := tls.Client(conn, s.tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("SMTP TLS negotiation failed; check the server name and certificate")
		}
		wire = tlsConn
	}
	client, err := smtp.NewClient(wire, s.host)
	if err != nil {
		return fmt.Errorf("SMTP greeting failed")
	}
	defer client.Close()
	if !s.implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return fmt.Errorf("SMTP server did not advertise STARTTLS")
		}
		if err := client.StartTLS(s.tlsConfig); err != nil {
			return fmt.Errorf("SMTP TLS negotiation failed; check the server name and certificate")
		}
	}
	if state, ok := client.TLSConnectionState(); !ok || !state.HandshakeComplete || len(state.VerifiedChains) == 0 {
		return fmt.Errorf("SMTP connection is not verified")
	}
	ok, mechanisms := client.Extension("AUTH")
	if !ok || !strings.Contains(" "+strings.Join(strings.Fields(strings.ToUpper(mechanisms)), " ")+" ", " PLAIN ") {
		return fmt.Errorf("SMTP server does not offer AUTH PLAIN over TLS")
	}
	if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
		return fmt.Errorf("SMTP authentication failed")
	}
	if err := client.Mail(s.from); err != nil {
		return fmt.Errorf("SMTP server rejected the sender")
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP server rejected the recipient")
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP server rejected the message")
	}
	if _, err := w.Write(data.Bytes()); err != nil {
		return fmt.Errorf("SMTP message write failed")
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP message was not confirmed by the server")
	}
	// DATA's final response is the acceptance signal; a QUIT failure does not
	// change it, and must not prompt the caller to send a duplicate.
	_ = client.Quit()
	return nil
}
