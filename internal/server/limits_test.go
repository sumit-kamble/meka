package server

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

func TestAdmissionLimitRejectsExcessAndRecovers(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnections = 4
	cfg.IdleTimeout = 10 * time.Second
	ts := newTestServer(t, cfg, nil)

	holders := make([]net.Conn, 4)
	readers := make([]*bufio.Reader, 4)
	for i := range holders {
		holders[i], readers[i] = dialServer(t, ts.addr)
		resp := roundTrip(t, holders[i], readers[i], "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
		if resp.status != 200 || resp.body != "Hello World" {
			t.Fatalf("holder %d: status=%d body=%q", i, resp.status, resp.body)
		}
		if got := resp.headers["connection"]; got != "keep-alive" {
			t.Fatalf("holder %d Connection = %q, want keep-alive", i, got)
		}
	}
	waitFor(t, 3*time.Second, "all holders active", func() bool {
		return ts.srv.Stats().ActiveConnections == 4
	})

	const extra = 3
	for i := 0; i < extra; i++ {
		conn, err := net.DialTimeout("tcp", ts.addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial beyond capacity %d: %v", i, err)
		}
		assertClosed(t, conn, time.Second)
		_ = conn.Close()
	}
	waitFor(t, 3*time.Second, "rejected connections counted", func() bool {
		return ts.srv.Stats().RejectedConnections == extra
	})

	stats := ts.srv.Stats()
	if stats.ActiveConnections != 4 {
		t.Fatalf("ActiveConnections = %d, want 4", stats.ActiveConnections)
	}
	if stats.PeakConnections != 4 {
		t.Fatalf("PeakConnections = %d, want 4", stats.PeakConnections)
	}

	// Closing one holder must free a slot for a new client.
	_ = holders[0].Close()
	waitFor(t, 3*time.Second, "slot released", func() bool {
		return ts.srv.Stats().ActiveConnections == 3
	})

	conn, br := dialServer(t, ts.addr)
	resp := roundTrip(t, conn, br, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
	if resp.status != 200 || resp.body != "Hello World" {
		t.Fatalf("replacement client: status=%d body=%q", resp.status, resp.body)
	}
	_ = conn.Close()
	if got := ts.srv.Stats().PeakConnections; got != 4 {
		t.Fatalf("PeakConnections = %d, want 4", got)
	}

	for _, h := range holders[1:] {
		_ = h.Close()
	}
	waitActiveZero(t, ts.srv)
}

type burstOutcome int

const (
	burstSuccess burstOutcome = iota
	burstRejected
	burstDialError
	burstFailure
)

func burstClient(addr string) burstOutcome {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return burstDialError
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return burstFailure
	}
	req := "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	if err := writeRawRequest(conn, req); err != nil {
		if isTimeout(err) {
			return burstFailure
		}
		return burstRejected
	}
	resp, err := readRawResponse(bufio.NewReader(conn))
	if err != nil {
		if isTimeout(err) {
			return burstFailure
		}
		return burstRejected
	}
	if resp.status != 200 || resp.body != "Hello World" {
		return burstFailure
	}
	return burstSuccess
}

func TestTrafficBurstBoundedAndRecovers(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnections = 32
	cfg.IdleTimeout = 30 * time.Second
	cfg.ReadTimeout = 5 * time.Second
	cfg.WriteTimeout = 5 * time.Second
	ts := newTestServer(t, cfg, nil)

	holders := make([]net.Conn, cfg.MaxConnections)
	readers := make([]*bufio.Reader, cfg.MaxConnections)
	for i := range holders {
		holders[i], readers[i] = dialServer(t, ts.addr)
		resp := roundTrip(t, holders[i], readers[i], "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
		if resp.status != 200 || resp.body != "Hello World" {
			t.Fatalf("holder %d: status=%d body=%q", i, resp.status, resp.body)
		}
	}
	waitFor(t, 3*time.Second, "all slots held", func() bool {
		return ts.srv.Stats().ActiveConnections == int64(cfg.MaxConnections)
	})

	const attempts = 150
	outcomes := make([]burstOutcome, attempts)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			outcomes[i] = burstClient(ts.addr)
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	burstStart := time.Now()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("burst clients did not finish")
	}
	elapsed := time.Since(burstStart)

	var successes, rejected, dialErrors, failures int
	for _, o := range outcomes {
		switch o {
		case burstSuccess:
			successes++
		case burstRejected:
			rejected++
		case burstDialError:
			dialErrors++
		default:
			failures++
		}
	}
	t.Logf("burst attempts=%d success=%d rejected=%d dialErrors=%d failures=%d elapsed=%s",
		attempts, successes, rejected, dialErrors, failures, elapsed)

	if failures > 0 {
		t.Fatalf("%d burst clients timed out or got unexpected responses", failures)
	}
	if successes != 0 {
		t.Fatalf("burst had %d successes while all %d slots were held", successes, cfg.MaxConnections)
	}
	if rejected+dialErrors != attempts {
		t.Fatalf("rejected(%d)+dialErrors(%d) != attempts(%d)", rejected, dialErrors, attempts)
	}

	stats := ts.srv.Stats()
	if stats.PeakConnections > int64(cfg.MaxConnections) {
		t.Fatalf("PeakConnections = %d, want <= %d", stats.PeakConnections, cfg.MaxConnections)
	}
	if stats.PeakConnections != int64(cfg.MaxConnections) {
		t.Fatalf("PeakConnections = %d, want %d", stats.PeakConnections, cfg.MaxConnections)
	}
	if stats.RejectedConnections == 0 {
		t.Fatal("RejectedConnections = 0, want > 0")
	}
	if stats.ActiveConnections != int64(cfg.MaxConnections) {
		t.Fatalf("ActiveConnections after burst = %d, want %d", stats.ActiveConnections, cfg.MaxConnections)
	}

	// Existing connections must remain healthy after the burst.
	for i := range holders {
		_ = holders[i].SetDeadline(time.Now().Add(5 * time.Second))
		resp := roundTrip(t, holders[i], readers[i], "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
		if resp.status != 200 || resp.body != "Hello World" {
			t.Fatalf("holder %d after burst: status=%d body=%q", i, resp.status, resp.body)
		}
	}

	for _, c := range holders {
		_ = c.Close()
	}
	waitActiveZero(t, ts.srv)
	waitFor(t, 3*time.Second, "rejected count to settle", func() bool {
		return ts.srv.Stats().RejectedConnections >= int64(rejected)
	})

	conn, br := dialServer(t, ts.addr)
	resp := roundTrip(t, conn, br, "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.status != 200 || resp.body != "Hello World" {
		t.Fatalf("recovery client: status=%d body=%q", resp.status, resp.body)
	}
}

func TestPeerResetDuringRead(t *testing.T) {
	ts := newTestServer(t, testConfig(), nil)

	conn, _ := dialServer(t, ts.addr)
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection type = %T, want *net.TCPConn", conn)
	}
	if _, err := io.WriteString(conn, "GET /hello HTTP/1.1\r\nHost: x\r\n"); err != nil {
		t.Fatalf("write partial request: %v", err)
	}
	if err := tcp.SetLinger(0); err != nil {
		t.Fatalf("SetLinger(0): %v", err)
	}
	if err := tcp.Close(); err != nil {
		t.Fatalf("close with reset: %v", err)
	}

	waitFor(t, 3*time.Second, "peer error recorded", func() bool {
		return ts.srv.Stats().PeerErrors >= 1
	})
	waitActiveZero(t, ts.srv)

	conn2, br2 := dialServer(t, ts.addr)
	resp := roundTrip(t, conn2, br2, "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.status != 200 || resp.body != "Hello World" {
		t.Fatalf("follow-up response = %d %q", resp.status, resp.body)
	}
}

func TestPeerResetDuringWrite(t *testing.T) {
	cfg := testConfig()
	cfg.WriteTimeout = 5 * time.Second
	started := make(chan struct{})
	release := make(chan struct{})
	body := bytes.Repeat([]byte("y"), 16<<20)
	var once sync.Once

	ts := newTestServer(t, cfg, HandlerFunc(func(req *parser.Request) *protocol.Response {
		if req.Path != "/big" {
			return protocol.Text(protocol.StatusOK, "Hello World")
		}
		once.Do(func() { close(started) })
		<-release
		return protocol.NewResponse(protocol.StatusOK, body)
	}))

	conn, _ := dialServer(t, ts.addr)
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection type = %T, want *net.TCPConn", conn)
	}
	if _, err := io.WriteString(conn, "GET /big HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}
	if err := tcp.SetLinger(0); err != nil {
		t.Fatalf("SetLinger(0): %v", err)
	}
	if err := tcp.Close(); err != nil {
		t.Fatalf("close with reset: %v", err)
	}
	close(release)

	waitFor(t, 3*time.Second, "peer error recorded", func() bool {
		return ts.srv.Stats().PeerErrors >= 1
	})
	waitActiveZero(t, ts.srv)

	conn2, br2 := dialServer(t, ts.addr)
	resp := roundTrip(t, conn2, br2, "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.status != 200 || resp.body != "Hello World" {
		t.Fatalf("follow-up response = %d %q", resp.status, resp.body)
	}
}

func TestHalfCloseReceivesResponse(t *testing.T) {
	ts := newTestServer(t, testConfig(), nil)

	conn, br := dialServer(t, ts.addr)
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection type = %T, want *net.TCPConn", conn)
	}
	if _, err := io.WriteString(conn, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if err := tcp.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	resp, err := readRawResponse(br)
	if err != nil {
		t.Fatalf("read response after half-close: %v", err)
	}
	if resp.status != 200 || resp.body != "Hello World" {
		t.Fatalf("response = %d %q", resp.status, resp.body)
	}
	assertClosed(t, conn, time.Second)
	waitActiveZero(t, ts.srv)

	stats := ts.srv.Stats()
	if stats.RequestsServed != 1 {
		t.Fatalf("RequestsServed = %d, want 1", stats.RequestsServed)
	}
	if stats.PeerErrors != 0 {
		t.Fatalf("PeerErrors = %d, want 0", stats.PeerErrors)
	}
}

func TestHandlerConnectionCloseIsHonored(t *testing.T) {
	ts := newTestServer(t, testConfig(), HandlerFunc(func(*parser.Request) *protocol.Response {
		resp := protocol.Text(protocol.StatusOK, "bye")
		resp.SetHeader("Connection", "close")
		return resp
	}))

	conn, br := dialServer(t, ts.addr)
	resp := roundTrip(t, conn, br, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
	if resp.status != 200 || resp.body != "bye" {
		t.Fatalf("response = %d %q", resp.status, resp.body)
	}
	if got := resp.headers["connection"]; got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}
	assertClosed(t, conn, time.Second)
	waitActiveZero(t, ts.srv)
}

func TestHandlerPanicProduces500(t *testing.T) {
	ts := newTestServer(t, testConfig(), HandlerFunc(func(*parser.Request) *protocol.Response {
		panic("boom")
	}))

	conn, br := dialServer(t, ts.addr)
	resp := roundTrip(t, conn, br, "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.status != 500 || resp.body != "Internal Server Error\n" {
		t.Fatalf("response = %d %q", resp.status, resp.body)
	}
	waitActiveZero(t, ts.srv)
}

func TestConnectionChurnNoGoroutineGrowth(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConnections = 1024
	cfg.IdleTimeout = 10 * time.Second
	ts := newTestServer(t, cfg, nil)

	// Warm up runtime networking, GC workers, and the accept loop.
	failed, ok := runCloseClients(ts.addr, 10)
	if !ok || len(failed) > 0 {
		t.Fatalf("warm-up failed: ok=%v failed=%v", ok, failed)
	}
	waitActiveZero(t, ts.srv)
	heapAlloc() // force GC so background workers exist before the baseline
	baseline := runtime.NumGoroutine()
	slack := goroutineSlack()

	const rounds = 4
	const perRound = 100
	for round := 0; round < rounds; round++ {
		failed, ok := runCloseClients(ts.addr, perRound)
		if !ok {
			t.Fatalf("round %d timed out", round)
		}
		if len(failed) > 0 {
			t.Fatalf("round %d: %d clients failed; first: %v", round, len(failed), failed[0])
		}
		waitActiveZero(t, ts.srv)
		waitFor(t, 5*time.Second, fmt.Sprintf("round %d goroutines <= baseline+slack", round), func() bool {
			return runtime.NumGoroutine() <= baseline+slack
		})
		heap := heapAlloc()
		g := runtime.NumGoroutine()
		t.Logf("round %d: goroutines=%d (baseline %d, slack %d) heap=%d KiB",
			round, g, baseline, slack, heap/1024)
	}

	stats := ts.srv.Stats()
	want := int64(10 + rounds*perRound)
	if stats.RequestsServed != want {
		t.Fatalf("RequestsServed = %d, want %d", stats.RequestsServed, want)
	}
	if stats.AcceptedConnections != want {
		t.Fatalf("AcceptedConnections = %d, want %d", stats.AcceptedConnections, want)
	}
	if stats.RejectedConnections != 0 {
		t.Fatalf("RejectedConnections = %d, want 0", stats.RejectedConnections)
	}
}
