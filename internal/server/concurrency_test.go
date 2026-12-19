package server

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"runtime"
	"testing"
	"time"
)

func dialWithRetry(addr string, slots chan struct{}, deadline time.Time) (net.Conn, error) {
	backoff := 2 * time.Millisecond
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("dial %s: deadline exceeded", addr)
		}
		if slots != nil {
			slots <- struct{}{}
		}
		timeout := 2 * time.Second
		if remaining < timeout {
			timeout = remaining
		}
		conn, err := net.DialTimeout("tcp", addr, timeout)
		if slots != nil {
			<-slots
		}
		if err == nil {
			return conn, nil
		}
		if time.Until(deadline) <= 0 {
			return nil, err
		}
		// Retry transient failures such as a full listen backlog.
		time.Sleep(backoff)
		if backoff < 25*time.Millisecond {
			backoff *= 2
		}
	}
}

func runConcurrentClient(addr string, dialSlots chan struct{}, start <-chan struct{}, ready chan<- struct{}, release <-chan struct{}) error {
	<-start
	dialDeadline := time.Now().Add(20 * time.Second)
	conn, err := dialWithRetry(addr, dialSlots, dialDeadline)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return fmt.Errorf("set deadline: %w", err)
	}
	br := bufio.NewReaderSize(conn, 4096)

	const keepAliveReq = "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"
	if err := writeRawRequest(conn, keepAliveReq); err != nil {
		return fmt.Errorf("write first request: %w", err)
	}
	resp, err := readRawResponse(br)
	if err != nil {
		return fmt.Errorf("read first response: %w", err)
	}
	if resp.status != 200 || resp.body != "Hello World" {
		return fmt.Errorf("first response: status=%d body=%q", resp.status, resp.body)
	}
	if got := resp.headers["connection"]; got != "keep-alive" {
		return fmt.Errorf("first response Connection=%q, want keep-alive", got)
	}

	ready <- struct{}{}
	<-release

	const closeReq = "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
	if err := writeRawRequest(conn, closeReq); err != nil {
		return fmt.Errorf("write second request: %w", err)
	}
	resp, err = readRawResponse(br)
	if err != nil {
		return fmt.Errorf("read second response: %w", err)
	}
	if resp.status != 200 || resp.body != "Hello World" {
		return fmt.Errorf("second response: status=%d body=%q", resp.status, resp.body)
	}
	if got := resp.headers["connection"]; got != "close" {
		return fmt.Errorf("second response Connection=%q, want close", got)
	}
	return nil
}

type scenarioMetrics struct {
	clients            int
	peak               int64
	acceptedDelta      int64
	requestsDelta      int64
	rejectedDelta      int64
	baselineGoroutines int
	duringGoroutines   int
	afterGoroutines    int
	baselineHeap       uint64
	duringHeap         uint64
	afterHeap          uint64
	waveElapsed        time.Duration
	totalElapsed       time.Duration
}

func runConcurrentScenario(t *testing.T, n int) scenarioMetrics {
	t.Helper()

	cfg := DefaultConfig()
	cfg.MaxConnections = 1200
	cfg.IdleTimeout = 30 * time.Second
	cfg.ReadTimeout = 15 * time.Second
	cfg.WriteTimeout = 15 * time.Second
	ts := newTestServer(t, cfg, helloHandler())

	// Warm up runtime networking, GC workers, and the accept loop before
	// measuring the baseline.
	failed, ok := runCloseClients(ts.addr, 1)
	if !ok || len(failed) > 0 {
		t.Fatalf("warm-up failed: ok=%v failed=%v", ok, failed)
	}
	waitActiveZero(t, ts.srv)
	baseStats := ts.srv.Stats()
	baseHeap := heapAlloc()
	baseG := runtime.NumGoroutine()
	slack := goroutineSlack()

	start := make(chan struct{})
	ready := make(chan struct{}, n)
	release := make(chan struct{})
	releaseClosed := false
	defer func() {
		if !releaseClosed {
			close(release)
		}
	}()

	errs := make(chan error, n)
	// Throttle connection establishment to stay below OS listen-backlog limits
	// on platforms that refuse excess handshakes; all n connections remain open
	// concurrently once established.
	dialSlots := make(chan struct{}, 4)
	for i := 0; i < n; i++ {
		go func() {
			errs <- runConcurrentClient(ts.addr, dialSlots, start, ready, release)
		}()
	}

	totalStart := time.Now()
	close(start)

	for i := 0; i < n; i++ {
		select {
		case <-ready:
		case <-time.After(20 * time.Second):
			t.Fatalf("timed out waiting for clients to become ready (%d/%d)", i, n)
		}
	}
	waitFor(t, 5*time.Second, "all clients active", func() bool {
		return ts.srv.Stats().ActiveConnections == int64(n)
	})
	duringStats := ts.srv.Stats()
	duringG := runtime.NumGoroutine()
	duringHeap := heapAlloc()

	waveStart := time.Now()
	close(release)
	releaseClosed = true

	var failures []error
	for i := 0; i < n; i++ {
		select {
		case err := <-errs:
			if err != nil {
				failures = append(failures, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("timed out waiting for clients to finish (%d/%d)", i, n)
		}
	}
	waveElapsed := time.Since(waveStart)
	totalElapsed := time.Since(totalStart)
	if len(failures) > 0 {
		t.Fatalf("%d/%d clients failed; first: %v", len(failures), n, failures[0])
	}

	waitActiveZero(t, ts.srv)
	waitFor(t, 5*time.Second, "goroutines to return to baseline", func() bool {
		return runtime.NumGoroutine() <= baseG+slack
	})
	finalStats := ts.srv.Stats()
	afterG := runtime.NumGoroutine()
	afterHeap := heapAlloc()

	if got := duringStats.ActiveConnections; got != int64(n) {
		t.Errorf("during ActiveConnections = %d, want %d", got, n)
	}
	if got := finalStats.PeakConnections; got != int64(n) {
		t.Errorf("PeakConnections = %d, want %d", got, n)
	}
	if got := finalStats.AcceptedConnections - baseStats.AcceptedConnections; got != int64(n) {
		t.Errorf("AcceptedConnections delta = %d, want %d", got, n)
	}
	if got := finalStats.RequestsServed - baseStats.RequestsServed; got != int64(2*n) {
		t.Errorf("RequestsServed delta = %d, want %d", got, 2*n)
	}
	if got := finalStats.RejectedConnections - baseStats.RejectedConnections; got != 0 {
		t.Errorf("RejectedConnections delta = %d, want 0", got)
	}
	if got := finalStats.ActiveConnections; got != 0 {
		t.Errorf("final ActiveConnections = %d, want 0", got)
	}
	if got := finalStats.ParseErrors; got != 0 {
		t.Errorf("ParseErrors = %d, want 0", got)
	}

	return scenarioMetrics{
		clients:            n,
		peak:               finalStats.PeakConnections,
		acceptedDelta:      finalStats.AcceptedConnections - baseStats.AcceptedConnections,
		requestsDelta:      finalStats.RequestsServed - baseStats.RequestsServed,
		rejectedDelta:      finalStats.RejectedConnections - baseStats.RejectedConnections,
		baselineGoroutines: baseG,
		duringGoroutines:   duringG,
		afterGoroutines:    afterG,
		baselineHeap:       baseHeap,
		duringHeap:         duringHeap,
		afterHeap:          afterHeap,
		waveElapsed:        waveElapsed,
		totalElapsed:       totalElapsed,
	}
}

func TestConcurrentClients(t *testing.T) {
	for _, n := range []int{10, 100, 1000} {
		t.Run(fmt.Sprintf("%d_clients", n), func(t *testing.T) {
			m := runConcurrentScenario(t, n)
			t.Logf("clients=%d peak=%d g_base=%d g_during=%d g_after=%d wave=%s total=%s",
				m.clients, m.peak, m.baselineGoroutines, m.duringGoroutines, m.afterGoroutines,
				m.waveElapsed, m.totalElapsed)
		})
	}
}

func TestResourceUsage(t *testing.T) {
	if testing.Short() {
		t.Skip("resource usage measurement skipped in -short mode")
	}
	t.Logf("%-8s %-6s %-7s %-9s %-8s %-11s %-15s %-14s %-12s %-12s",
		"clients", "peak", "g_base", "g_during", "g_after", "heap_base_KB", "heap_during_KB", "heap_after_KB", "wave_req/s", "total_req/s")
	for _, n := range []int{10, 100, 1000} {
		m := runConcurrentScenario(t, n)
		waveRate := float64(n) / m.waveElapsed.Seconds()
		totalRate := float64(2*n) / m.totalElapsed.Seconds()
		t.Logf("%-8d %-6d %-7d %-9d %-8d %-11d %-15d %-14d %-12.0f %-12.0f",
			m.clients, m.peak, m.baselineGoroutines, m.duringGoroutines, m.afterGoroutines,
			m.baselineHeap/1024, m.duringHeap/1024, m.afterHeap/1024, waveRate, totalRate)
	}
}

func BenchmarkKeepAlive(b *testing.B) {
	srv := New(DefaultConfig(), helloHandler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		<-serveDone
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Minute)); err != nil {
		b.Fatalf("set deadline: %v", err)
	}
	br := bufio.NewReaderSize(conn, 4096)
	const req = "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"

	if err := writeRawRequest(conn, req); err != nil {
		b.Fatalf("warm-up write: %v", err)
	}
	if _, err := readRawResponse(br); err != nil {
		b.Fatalf("warm-up read: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := writeRawRequest(conn, req); err != nil {
			b.Fatalf("write: %v", err)
		}
		resp, err := readRawResponse(br)
		if err != nil {
			b.Fatalf("read: %v", err)
		}
		if resp.status != 200 || resp.body != "Hello World" {
			b.Fatalf("unexpected response: status=%d body=%q", resp.status, resp.body)
		}
	}
	b.StopTimer()
}
