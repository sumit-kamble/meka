package server

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

func TestShutdownClosesIdleConnections(t *testing.T) {
	cfg := testConfig()
	cfg.IdleTimeout = 10 * time.Second
	ts := newTestServer(t, cfg, nil)

	conns := make([]net.Conn, 3)
	for i := range conns {
		conn, br := dialServer(t, ts.addr)
		conns[i] = conn
		resp := roundTrip(t, conn, br, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
		if resp.status != 200 || resp.body != "Hello World" {
			t.Fatalf("client %d: status=%d body=%q", i, resp.status, resp.body)
		}
	}
	waitFor(t, 3*time.Second, "idle connections active", func() bool {
		return ts.srv.Stats().ActiveConnections == 3
	})

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ts.srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Shutdown took %v; idle connections should close promptly", elapsed)
	}
	if err := ts.waitServe(t); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	waitActiveZero(t, ts.srv)

	for _, conn := range conns {
		assertClosed(t, conn, time.Second)
	}
	stats := ts.srv.Stats()
	if stats.IdleTimeouts != 0 || stats.PeerErrors != 0 {
		t.Fatalf("shutdown of idle connections affected timeouts/errors: %+v", stats)
	}
	if conn, err := net.DialTimeout("tcp", ts.addr, 300*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("dial succeeded after Shutdown")
	}
	if err := ts.srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}

func TestShutdownWaitsForActiveRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	handler := HandlerFunc(func(*parser.Request) *protocol.Response {
		close(started)
		<-release
		return protocol.Text(protocol.StatusOK, "done")
	})
	ts := newTestServer(t, testConfig(), handler)

	conn, br := dialServer(t, ts.addr)
	if _, err := io.WriteString(conn, "GET /block HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}

	shutdownResult := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownResult <- ts.srv.Shutdown(ctx)
	}()

	select {
	case err := <-shutdownResult:
		t.Fatalf("Shutdown returned before handler completed: %v", err)
	case <-time.After(75 * time.Millisecond):
	}

	close(release)
	resp, err := readRawResponse(br)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.status != 200 || resp.body != "done" {
		t.Fatalf("response = %d %q", resp.status, resp.body)
	}
	if got := resp.headers["connection"]; got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}
	select {
	case err := <-shutdownResult:
		if err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not return after request finished")
	}

	assertClosed(t, conn, time.Second)
	if err := ts.waitServe(t); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	waitActiveZero(t, ts.srv)
	if got := ts.srv.Stats().RequestsServed; got != 1 {
		t.Fatalf("RequestsServed = %d, want 1", got)
	}
}

func TestShutdownTimeoutForceClosesConnections(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	handler := HandlerFunc(func(*parser.Request) *protocol.Response {
		close(started)
		<-release
		return protocol.Text(protocol.StatusOK, "late")
	})
	ts := newTestServer(t, testConfig(), handler)

	conn, _ := dialServer(t, ts.addr)
	if _, err := io.WriteString(conn, "GET /block HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	err := ts.srv.Shutdown(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want context.DeadlineExceeded", err)
	}
	assertClosed(t, conn, time.Second)
	if got := ts.srv.Stats().ActiveConnections; got != 1 {
		t.Fatalf("ActiveConnections while handler blocked = %d, want 1", got)
	}

	close(release)
	waitActiveZero(t, ts.srv)
	if got := ts.srv.Stats().RequestsServed; got != 0 {
		t.Fatalf("RequestsServed = %d, want 0 (write to closed connection must fail)", got)
	}
	if err := ts.waitServe(t); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if err := ts.srv.Shutdown(ctx2); err != nil {
		t.Fatalf("second Shutdown after handler exit: %v", err)
	}
}

func TestShutdownStopsAcceptingAndIsIdempotent(t *testing.T) {
	ts := newTestServer(t, testConfig(), nil)
	conn, _ := dialServer(t, ts.addr)
	waitFor(t, 3*time.Second, "idle connection active", func() bool {
		return ts.srv.Stats().ActiveConnections == 1
	})

	if err := ts.srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := ts.srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	if err := ts.waitServe(t); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	assertClosed(t, conn, time.Second)
	waitActiveZero(t, ts.srv)
	if c, err := net.DialTimeout("tcp", ts.addr, 300*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("dial succeeded after Shutdown")
	}
}

func TestServeAfterShutdownReturnsErrServerClosed(t *testing.T) {
	srv := New(DefaultConfig(), nil)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	err = srv.Serve(ln)
	if !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("listener still accepting after Serve refused it")
	}
}

func TestCloseImmediatelyStops(t *testing.T) {
	ts := newTestServer(t, testConfig(), nil)
	conn, _ := dialServer(t, ts.addr)
	waitFor(t, 3*time.Second, "idle connection active", func() bool {
		return ts.srv.Stats().ActiveConnections == 1
	})

	if err := ts.srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := ts.waitServe(t); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("Serve error = %v, want ErrServerClosed", err)
	}
	assertClosed(t, conn, time.Second)
	waitActiveZero(t, ts.srv)
	if err := ts.srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown after Close: %v", err)
	}
}
