// Package server provides connection management, timeouts, admission control,
// and graceful shutdown for the HTTP/1.1 server.
package server

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

// ErrServerClosed is returned by Serve after Shutdown or Close.
var ErrServerClosed = errors.New("server: server closed")

// Handler produces a response for a parsed request.
type Handler interface {
	Serve(*parser.Request) *protocol.Response
}

// HandlerFunc adapts a function to a Handler.
type HandlerFunc func(*parser.Request) *protocol.Response

// Serve calls f(req).
func (f HandlerFunc) Serve(req *parser.Request) *protocol.Response {
	return f(req)
}

// Config controls connection limits and deadlines. Zero or negative fields use
// their defaults from DefaultConfig.
type Config struct {
	// MaxConnections is the maximum number of open connections. Connections
	// accepted beyond this limit are closed immediately.
	MaxConnections int
	// IdleTimeout bounds how long a connection may wait for the next request
	// to start (before the first request and between keep-alive requests).
	IdleTimeout time.Duration
	// ReadTimeout bounds the total time to read one complete request once its
	// first byte has arrived.
	ReadTimeout time.Duration
	// WriteTimeout bounds the total time to write one complete response.
	WriteTimeout time.Duration
	// Limits bounds per-request parsing resources. Zero fields use the parser
	// defaults.
	Limits parser.Limits
}

// DefaultConfig returns the default connection management configuration.
func DefaultConfig() Config {
	return Config{
		MaxConnections: 1024,
		IdleTimeout:    60 * time.Second,
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   10 * time.Second,
		Limits:         parser.DefaultLimits(),
	}
}

func (c Config) withDefaults() Config {
	defaults := DefaultConfig()
	if c.MaxConnections <= 0 {
		c.MaxConnections = defaults.MaxConnections
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = defaults.IdleTimeout
	}
	if c.ReadTimeout <= 0 {
		c.ReadTimeout = defaults.ReadTimeout
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = defaults.WriteTimeout
	}
	return c
}

type connState int

const (
	connIdle connState = iota
	connActive
)

type conn struct {
	nc    net.Conn
	state connState
}

// Server manages a bounded set of HTTP/1.1 connections.
type Server struct {
	cfg     Config
	handler Handler

	mu        sync.Mutex
	draining  bool
	conns     map[*conn]struct{}
	listeners []net.Listener
	wg        sync.WaitGroup

	stats counters
}

// New returns a server using cfg and handler. A nil handler responds with 500.
func New(cfg Config, handler Handler) *Server {
	if handler == nil {
		handler = HandlerFunc(func(*parser.Request) *protocol.Response {
			return protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
		})
	}
	return &Server{
		cfg:     cfg.withDefaults(),
		handler: handler,
		conns:   make(map[*conn]struct{}),
	}
}

// Serve accepts connections from ln until ln fails, Shutdown is called, or
// Close is called. After Shutdown or Close it returns ErrServerClosed.
func (s *Server) Serve(ln net.Listener) error {
	if ln == nil {
		return errors.New("server: nil listener")
	}
	if !s.trackListener(ln) {
		_ = ln.Close()
		return ErrServerClosed
	}
	defer s.untrackListener(ln)

	var backoff time.Duration
	for {
		nc, err := ln.Accept()
		if err != nil {
			if s.isDraining() {
				return ErrServerClosed
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if backoff == 0 {
					backoff = 5 * time.Millisecond
				} else {
					backoff *= 2
				}
				if backoff > time.Second {
					backoff = time.Second
				}
				time.Sleep(backoff)
				continue
			}
			return err
		}
		backoff = 0
		s.admit(nc)
	}
}

func (s *Server) trackListener(ln net.Listener) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false
	}
	s.listeners = append(s.listeners, ln)
	return true
}

func (s *Server) untrackListener(ln net.Listener) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.listeners {
		if l == ln {
			s.listeners = append(s.listeners[:i], s.listeners[i+1:]...)
			return
		}
	}
}

// admit registers an accepted connection if capacity is available and the
// server is not draining; otherwise it closes the connection immediately.
func (s *Server) admit(nc net.Conn) {
	c := &conn{nc: nc}
	s.mu.Lock()
	if s.draining || len(s.conns) >= s.cfg.MaxConnections {
		s.mu.Unlock()
		s.stats.rejected.Add(1)
		_ = nc.Close()
		return
	}
	s.conns[c] = struct{}{}
	s.stats.accepted.Add(1)
	active := s.stats.active.Add(1)
	s.stats.updatePeak(active)
	s.wg.Add(1)
	s.mu.Unlock()

	go s.serveConn(c)
}

func (s *Server) removeConn(c *conn) {
	s.mu.Lock()
	if _, ok := s.conns[c]; ok {
		delete(s.conns, c)
		s.stats.active.Add(-1)
	}
	s.mu.Unlock()
}

// activate marks a connection active. It returns false while the server is
// draining, in which case the connection must not start another request.
func (s *Server) activate(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false
	}
	c.state = connActive
	return true
}

// deactivate marks a connection idle after a completed keep-alive request. It
// returns false while draining so the connection closes instead of waiting.
func (s *Server) deactivate(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false
	}
	c.state = connIdle
	return true
}

func (s *Server) isDraining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

// Shutdown stops accepting new connections, closes idle connections, and waits
// for active requests to finish. If ctx expires first, remaining connections
// are force-closed and ctx.Err() is returned. Shutdown is safe to call more
// than once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.draining = true
	listeners := s.listeners
	s.listeners = nil
	var idle []*conn
	for c := range s.conns {
		if c.state == connIdle {
			idle = append(idle, c)
		}
	}
	s.mu.Unlock()

	for _, ln := range listeners {
		_ = ln.Close()
	}
	for _, c := range idle {
		_ = c.nc.Close()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.forceCloseConns()
		return ctx.Err()
	}
}

// Close immediately stops the server, closing all listeners and connections.
// It does not wait for active handlers to return.
func (s *Server) Close() error {
	s.mu.Lock()
	s.draining = true
	listeners := s.listeners
	s.listeners = nil
	s.mu.Unlock()

	var firstErr error
	for _, ln := range listeners {
		if err := ln.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.forceCloseConns()
	return firstErr
}

func (s *Server) forceCloseConns() {
	s.mu.Lock()
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.nc.Close()
	}
}
