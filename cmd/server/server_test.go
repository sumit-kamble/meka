package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sumit-kamble/meka/internal/server"
)

type testResponse struct {
	status  int
	headers map[string][]string
	body    []byte
}

func startTestServer(t *testing.T) (net.Conn, *bufio.Reader) {
	t.Helper()

	srv := server.New(server.DefaultConfig(), newRouter())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		_ = srv.Close()
		<-serveDone
		t.Fatalf("dial test server: %v", err)
	}
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("SetDeadline() error = %v", err)
	}
	t.Cleanup(func() {
		client.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown() error = %v", err)
		}
		select {
		case err := <-serveDone:
			if err != nil && !errors.Is(err, server.ErrServerClosed) {
				t.Errorf("Serve() error = %v", err)
			}
		case <-time.After(time.Second):
			t.Errorf("Serve did not return after Shutdown")
		}
	})

	return client, bufio.NewReader(client)
}

func send(t *testing.T, conn net.Conn, request string) {
	t.Helper()
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write request: %v", err)
	}
}

func readResponse(t *testing.T, reader *bufio.Reader, expectBody bool) testResponse {
	t.Helper()

	statusLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.HasSuffix(statusLine, "\r\n") {
		t.Fatalf("status line does not end with CRLF: %q", statusLine)
	}
	parts := strings.Split(strings.TrimSuffix(statusLine, "\r\n"), " ")
	if len(parts) < 2 {
		t.Fatalf("malformed status line: %q", statusLine)
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		t.Fatalf("parse status %q: %v", parts[1], err)
	}

	headers := make(map[string][]string)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" {
			break
		}
		name, value, ok := strings.Cut(strings.TrimSuffix(line, "\r\n"), ":")
		if !ok {
			t.Fatalf("malformed response header: %q", line)
		}
		key := strings.ToLower(name)
		headers[key] = append(headers[key], strings.TrimSpace(value))
	}

	response := testResponse{status: status, headers: headers}
	if !expectBody || status == 204 || status == 304 || (status >= 100 && status < 200) {
		return response
	}

	values := headers["content-length"]
	if len(values) != 1 {
		t.Fatalf("Content-Length values = %#v", values)
	}
	length, err := strconv.Atoi(values[0])
	if err != nil {
		t.Fatalf("parse Content-Length: %v", err)
	}
	response.body = make([]byte, length)
	if _, err := io.ReadFull(reader, response.body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return response
}

func headerValue(headers map[string][]string, name string) string {
	values := headers[strings.ToLower(name)]
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func TestEndToEndGETHello(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /hello HTTP/1.1\r\nHost: localhost\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := string(response.body); got != "Hello World" {
		t.Fatalf("body = %q", got)
	}
	if got := headerValue(response.headers, "Connection"); got != "keep-alive" {
		t.Fatalf("Connection = %q", got)
	}
	if got := headerValue(response.headers, "Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
}

func TestEndToEndHEAD(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "HEAD /hello HTTP/1.1\r\nHost: localhost\r\n\r\n")

	response := readResponse(t, reader, false)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := headerValue(response.headers, "Content-Length"); got != "11" {
		t.Fatalf("Content-Length = %q, want 11", got)
	}
	if len(response.body) != 0 {
		t.Fatalf("HEAD response had body %q", response.body)
	}
}

func TestEndToEndPOSTEcho(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Type: text/plain\r\nContent-Length: 5\r\n\r\nhello")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := string(response.body); got != "hello" {
		t.Fatalf("body = %q", got)
	}
	if got := headerValue(response.headers, "Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type = %q", got)
	}
}

func TestEndToEndPUTEcho(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "PUT /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 3\r\n\r\nabc")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := string(response.body); got != "abc" {
		t.Fatalf("body = %q", got)
	}
}

func TestEndToEndChunkedEcho(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "POST /echo HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nWiki\r\n5\r\npedia\r\n0\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := string(response.body); got != "Wikipedia" {
		t.Fatalf("body = %q", got)
	}
}

func TestEndToEndDELETEHello(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "DELETE /hello HTTP/1.1\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 204 {
		t.Fatalf("status = %d, want 204", response.status)
	}
	if len(response.body) != 0 {
		t.Fatalf("204 response had body %q", response.body)
	}
	if got := headerValue(response.headers, "Content-Length"); got != "" {
		t.Fatalf("204 Content-Length = %q, want none", got)
	}
}

func TestEndToEndGreetQuery(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /greet?name=Sam%20Smith HTTP/1.1\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := string(response.body); got != "Hello, Sam Smith!" {
		t.Fatalf("body = %q", got)
	}
}

func TestEndToEndKeepAlive(t *testing.T) {
	conn, reader := startTestServer(t)

	send(t, conn, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n")
	first := readResponse(t, reader, true)
	if first.status != 200 || string(first.body) != "Hello World" {
		t.Fatalf("first response = %d %q", first.status, first.body)
	}

	send(t, conn, "GET /greet?name=Sam HTTP/1.1\r\nHost: x\r\n\r\n")
	second := readResponse(t, reader, true)
	if second.status != 200 || string(second.body) != "Hello, Sam!" {
		t.Fatalf("second response = %d %q", second.status, second.body)
	}
}

func TestEndToEndPipelinedRequests(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"+
		"GET /greet?name=Sam HTTP/1.1\r\nHost: x\r\n\r\n")

	first := readResponse(t, reader, true)
	if first.status != 200 || string(first.body) != "Hello World" {
		t.Fatalf("first response = %d %q", first.status, first.body)
	}
	second := readResponse(t, reader, true)
	if second.status != 200 || string(second.body) != "Hello, Sam!" {
		t.Fatalf("second response = %d %q", second.status, second.body)
	}
}

func TestEndToEndConnectionClose(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /hello HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 200 {
		t.Fatalf("status = %d, want 200", response.status)
	}
	if got := headerValue(response.headers, "Connection"); got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("read after close = %v, want io.EOF", err)
	}
}

func TestEndToEndMalformedRequest(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 400 {
		t.Fatalf("status = %d, want 400", response.status)
	}
	if got := string(response.body); got != "Bad Request\n" {
		t.Fatalf("body = %q", got)
	}
	if got := headerValue(response.headers, "Connection"); got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}
}

func TestEndToEndUnsupportedVersion(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET / HTTP/1.0\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 505 {
		t.Fatalf("status = %d, want 505", response.status)
	}
}

func TestEndToEndMethodNotAllowed(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /echo HTTP/1.1\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 405 {
		t.Fatalf("status = %d, want 405", response.status)
	}
	if got := headerValue(response.headers, "Allow"); got != "POST, PUT" {
		t.Fatalf("Allow = %q, want POST, PUT", got)
	}
}

func TestEndToEndNotFound(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "GET /missing HTTP/1.1\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 404 {
		t.Fatalf("status = %d, want 404", response.status)
	}
}

func TestEndToEndUnsupportedMethod(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "PATCH /hello HTTP/1.1\r\nHost: x\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 501 {
		t.Fatalf("status = %d, want 501", response.status)
	}
}

func TestEndToEndConflictingContentLength(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\nContent-Length: 6\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 400 {
		t.Fatalf("status = %d, want 400", response.status)
	}
}

func TestEndToEndOversizedHeader(t *testing.T) {
	conn, reader := startTestServer(t)

	request := "GET / HTTP/1.1\r\nHost: x\r\nX-Long: " + strings.Repeat("a", 9000) + "\r\n\r\n"
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.WriteString(conn, request)
	}()

	response := readResponse(t, reader, true)
	if response.status != 431 {
		t.Fatalf("status = %d, want 431", response.status)
	}
	<-done
}

func TestEndToEndBodyTooLarge(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 2000000\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 413 {
		t.Fatalf("status = %d, want 413", response.status)
	}
}

func TestEndToEndUnsupportedTransferEncoding(t *testing.T) {
	conn, reader := startTestServer(t)
	send(t, conn, "POST /echo HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: gzip\r\n\r\n")

	response := readResponse(t, reader, true)
	if response.status != 501 {
		t.Fatalf("status = %d, want 501", response.status)
	}
}
