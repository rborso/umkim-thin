// Package recoverywriter is the internal, socket-only password writer. It owns
// the directory write credential; the public recovery pages do not.
package recoverywriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/recovery"
)

// PasswordWriter is the narrow capability the writer needs from the directory.
// Implementations authorize at the directory level too; this layer is not the
// only boundary.
type PasswordWriter interface {
	SetPassword(ctx context.Context, username, password string) error
}

type Server struct {
	Socket  string
	Service *recovery.Service
	Writer  PasswordWriter
	Timeout time.Duration
	mu      sync.Mutex
}

type request struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}
type response struct {
	OK bool `json:"ok"`
}

// Serve accepts JSON lines on the Unix socket. The socket directory is
// operator-owned; the writer runs with no Kubernetes API access and no route.
func (s *Server) Serve(ctx context.Context) error {
	if s.Timeout <= 0 {
		s.Timeout = 20 * time.Second
	}
	ln, err := net.Listen("unix", s.Socket)
	if err != nil {
		return fmt.Errorf("listening on writer socket: %w", err)
	}
	defer ln.Close()
	if err := os.Chmod(s.Socket, 0600); err != nil {
		return fmt.Errorf("protecting writer socket: %w", err)
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(s.Timeout))
	dec := json.NewDecoder(io.LimitReader(conn, 8<<10))
	dec.DisallowUnknownFields()
	var req request
	if err := dec.Decode(&req); err != nil || !validPassword(req.Password) || len(req.Token) < 40 || len(req.Token) > 64 {
		s.respond(conn, false)
		return
	}
	ok := s.reset(context.Background(), req.Token, req.Password)
	s.respond(conn, ok)
}

func (s *Server) respond(conn net.Conn, ok bool) {
	_ = json.NewEncoder(conn).Encode(response{OK: ok})
}

func (s *Server) reset(ctx context.Context, token, password string) bool {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	// Consume first: a second submission can never reuse the link.
	a, err := s.Service.ConsumeAndAuthorize(ctx, token)
	if err != nil {
		logReject("authorize", err)
		return false
	}
	if err := s.Writer.SetPassword(ctx, a.Username, password); err != nil {
		logReject("write", err)
		return false
	}
	return true
}

func validPassword(p string) bool {
	return len(p) >= 8 && len(p) <= 128 && strings.IndexAny(p, "\r\n\x00") < 0
}

func logReject(stage string, err error) {
	// Stage and category only: no token, username, password or directory text.
	log.Printf("password write rejected at %s: %v", stage, err)
}
