package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

func helloHandler() Handler {
	return HandlerFunc(func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "Hello World")
	})
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.MaxConnections = 1024
	cfg.IdleTimeout = 5 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	return cfg
}

type testServer struct {
	srv       *Server
	addr      string
	serveDone chan struct{}
	serveErr  error
}

func newTestServer(t *testing.T, cfg Config, handler Handler) *testServer {
	t.Helper()
	if handler == nil {
		handler = helloHandler()
	}
	srv := New(cfg, handler)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ts := &testServer{srv: srv, addr: ln.Addr().String(), serveDone: make(chan struct{})}
	go func() {
		ts.serveErr = srv.Serve(ln)
		close(ts.serveDone)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("cleanup Shutdown: %v", err)
		}
		select {
		case <-ts.serveDone:
		case <-time.After(2 * time.Second):
			t.Errorf("Serve did not return after cleanup Shutdown")
		}
	})
	return ts
}

func (ts *testServer) waitServe(t *testing.T) error {
	t.Helper()
	select {
	case <-ts.serveDone:
		return ts.serveErr
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return")
		return nil
	}
}

func dialServer(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		conn.Close()
		t.Fatalf("set deadline: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, bufio.NewReader(conn)
}

type rawResponse struct {
	status  int
	headers map[string]string
	body    string
}

func writeRawRequest(w io.Writer, req string) error {
	_, err := io.WriteString(w, req)
	return err
}

func readRawResponse(br *bufio.Reader) (rawResponse, error) {
	var resp rawResponse
	line, err := br.ReadString('\n')
	if err != nil {
		return resp, err
	}
	if !strings.HasSuffix(line, "\r\n") {
		return resp, fmt.Errorf("status line missing CRLF: %q", line)
	}
	parts := strings.SplitN(strings.TrimSuffix(line, "\r\n"), " ", 3)
	if len(parts) < 2 {
		return resp, fmt.Errorf("malformed status line %q", line)
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return resp, fmt.Errorf("parse status %q: %w", parts[1], err)
	}
	resp.status = status
	resp.headers = make(map[string]string)
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			return resp, err
		}
		if h == "\r\n" {
			break
		}
		if !strings.HasSuffix(h, "\r\n") {
			return resp, fmt.Errorf("header line missing CRLF: %q", h)
		}
		name, value, ok := strings.Cut(strings.TrimSuffix(h, "\r\n"), ":")
		if !ok {
			return resp, fmt.Errorf("malformed header line %q", h)
		}
		key := strings.ToLower(name)
		value = strings.TrimSpace(value)
		if prev, exists := resp.headers[key]; exists {
			resp.headers[key] = prev + ", " + value
		} else {
			resp.headers[key] = value
		}
	}
	if status == 204 || status == 304 || (status >= 100 && status < 200) {
		return resp, nil
	}
	if cl := resp.headers["content-length"]; cl != "" {
		n, err := strconv.Atoi(cl)
		if err != nil || n < 0 {
			return resp, fmt.Errorf("invalid content-length %q", cl)
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return resp, err
		}
		resp.body = string(body)
	}
	return resp, nil
}

func roundTrip(t *testing.T, w io.Writer, br *bufio.Reader, req string) rawResponse {
	t.Helper()
	if err := writeRawRequest(w, req); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := readRawResponse(br)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func waitActiveZero(t *testing.T, srv *Server) {
	t.Helper()
	waitFor(t, 5*time.Second, "active connections to reach zero", func() bool {
		return srv.Stats().ActiveConnections == 0
	})
}

func assertClosed(t *testing.T, conn net.Conn, within time.Duration) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	var buf [1]byte
	n, err := conn.Read(buf[:])
	if err == nil {
		t.Fatalf("connection still open: read %d byte(s)", n)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("connection was not closed within %v", within)
	}
}

func heapAlloc() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func goroutineSlack() int {
	return 16 + runtime.GOMAXPROCS(0)
}

func runCloseClients(addr string, n int) ([]error, bool) {
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = doCloseClient(addr)
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return nil, false
	}
	var failed []error
	for _, err := range errs {
		if err != nil {
			failed = append(failed, err)
		}
	}
	return failed, true
}

func doCloseClient(addr string) error {
	conn, err := dialWithRetry(addr, nil, time.Now().Add(10*time.Second))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	req := "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	if err := writeRawRequest(conn, req); err != nil {
		return err
	}
	resp, err := readRawResponse(bufio.NewReader(conn))
	if err != nil {
		return err
	}
	if resp.status != 200 || resp.body != "Hello World" {
		return fmt.Errorf("status=%d body=%q", resp.status, resp.body)
	}
	return nil
}
