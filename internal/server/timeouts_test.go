package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

func TestIdleTimeoutClosesConnection(t *testing.T) {
	cfg := testConfig()
	cfg.IdleTimeout = 150 * time.Millisecond
	ts := newTestServer(t, cfg, nil)

	conn, _ := dialServer(t, ts.addr)

	waitFor(t, 3*time.Second, "idle timeout", func() bool {
		return ts.srv.Stats().IdleTimeouts == 1
	})
	waitActiveZero(t, ts.srv)
	assertClosed(t, conn, 500*time.Millisecond)

	stats := ts.srv.Stats()
	if stats.PeerErrors != 0 || stats.ParseErrors != 0 || stats.ReadTimeouts != 0 {
		t.Fatalf("unexpected error counters: %+v", stats)
	}
}

func TestKeepAliveResetsIdleDeadline(t *testing.T) {
	cfg := testConfig()
	cfg.IdleTimeout = 800 * time.Millisecond
	ts := newTestServer(t, cfg, nil)

	conn, br := dialServer(t, ts.addr)
	const req = "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		resp := roundTrip(t, conn, br, req)
		if resp.status != 200 || resp.body != "Hello World" {
			t.Fatalf("request %d: status=%d body=%q", i, resp.status, resp.body)
		}
		if got := resp.headers["connection"]; got != "keep-alive" {
			t.Fatalf("request %d Connection = %q, want keep-alive", i, got)
		}
	}

	waitFor(t, 3*time.Second, "idle timeout after last request", func() bool {
		return ts.srv.Stats().IdleTimeouts == 1
	})
	waitActiveZero(t, ts.srv)
	assertClosed(t, conn, 500*time.Millisecond)
}

func TestReadTimeoutClosesSlowSender(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"partial headers", "GET /hello HTTP/1.1\r\nHost: x\r\n"},
		{"partial body", "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nabc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.IdleTimeout = 2 * time.Second
			cfg.ReadTimeout = 150 * time.Millisecond
			ts := newTestServer(t, cfg, nil)

			conn, _ := dialServer(t, ts.addr)
			if _, err := io.WriteString(conn, tc.payload); err != nil {
				t.Fatalf("write partial request: %v", err)
			}

			waitFor(t, 3*time.Second, "read timeout", func() bool {
				return ts.srv.Stats().ReadTimeouts == 1
			})
			waitActiveZero(t, ts.srv)
			assertClosed(t, conn, 500*time.Millisecond)

			stats := ts.srv.Stats()
			if stats.IdleTimeouts != 0 {
				t.Fatalf("IdleTimeouts = %d, want 0", stats.IdleTimeouts)
			}
			if stats.RequestsServed != 0 {
				t.Fatalf("RequestsServed = %d, want 0", stats.RequestsServed)
			}

			// The connection slot must be released for a new client.
			conn2, br2 := dialServer(t, ts.addr)
			resp := roundTrip(t, conn2, br2, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
			if resp.status != 200 || resp.body != "Hello World" {
				t.Fatalf("follow-up response = %d %q", resp.status, resp.body)
			}
		})
	}
}

func TestWriteTimeoutClosesSlowReader(t *testing.T) {
	cfg := testConfig()
	cfg.IdleTimeout = 2 * time.Second
	cfg.ReadTimeout = 2 * time.Second
	cfg.WriteTimeout = 150 * time.Millisecond

	body := bytes.Repeat([]byte("x"), 64<<10)
	srv := New(cfg, HandlerFunc(func(req *parser.Request) *protocol.Response {
		if req.Path == "/big" {
			return protocol.NewResponse(protocol.StatusOK, body)
		}
		return protocol.Text(protocol.StatusOK, "Hello World")
	}))
	serverSide, clientSide := net.Pipe()
	defer clientSide.Close()
	srv.admit(serverSide)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})

	req := "GET /big HTTP/1.1\r\nHost: x\r\n\r\n"
	writeDone := make(chan error, 1)
	go func() { writeDone <- writeRawRequest(clientSide, req) }()
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("write request: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request write did not complete")
	}

	// The client deliberately does not read the response. Since net.Pipe is
	// synchronous, the server's write blocks until WriteTimeout expires.
	waitFor(t, 3*time.Second, "write timeout", func() bool {
		return srv.Stats().WriteTimeouts == 1
	})
	waitActiveZero(t, srv)
	var buf [1]byte
	if _, err := clientSide.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("read after write timeout = %v, want io.EOF", err)
	}
}

func TestSlowClientsDoNotBlockHealthyClients(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnections = 10
	cfg.IdleTimeout = 5 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	ts := newTestServer(t, cfg, nil)

	var slow []net.Conn
	for i := 0; i < 5; i++ {
		conn, _ := dialServer(t, ts.addr)
		if _, err := io.WriteString(conn, "GET /hello HTTP/1.1\r\nHost: x\r\n"); err != nil {
			t.Fatalf("write slow request %d: %v", i, err)
		}
		slow = append(slow, conn)
	}
	waitFor(t, 3*time.Second, "slow connections active", func() bool {
		return ts.srv.Stats().ActiveConnections == 5
	})

	failed, ok := runCloseClients(ts.addr, 5)
	if !ok {
		t.Fatal("healthy clients did not finish")
	}
	if len(failed) > 0 {
		t.Fatalf("%d healthy clients failed; first: %v", len(failed), failed[0])
	}
	if got := ts.srv.Stats().ActiveConnections; got != 5 {
		t.Fatalf("ActiveConnections = %d, want 5 slow connections", got)
	}

	for _, conn := range slow {
		_ = conn.Close()
	}
	waitActiveZero(t, ts.srv)
}
