package parser

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func parseRaw(t *testing.T, raw string, limits Limits) (*Request, error) {
	t.Helper()
	return ReadRequest(bufio.NewReader(strings.NewReader(raw)), limits)
}

func mustParse(t *testing.T, raw string) *Request {
	t.Helper()
	req, err := parseRaw(t, raw, DefaultLimits())
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	return req
}

func requireStatus(t *testing.T, err error, want int) {
	t.Helper()
	var parseErr *Error
	if !errors.As(err, &parseErr) {
		t.Fatalf("error = %v, want *parser.Error with status %d", err, want)
	}
	if parseErr.Status != want {
		t.Fatalf("status = %d (%v), want %d", parseErr.Status, parseErr, want)
	}
}

func TestReadRequestMinimal(t *testing.T) {
	req := mustParse(t, "GET /hello HTTP/1.1\r\nHost: localhost\r\n\r\n")

	if req.Method != "GET" {
		t.Errorf("Method = %q", req.Method)
	}
	if req.Target != "/hello" {
		t.Errorf("Target = %q", req.Target)
	}
	if req.Path != "/hello" {
		t.Errorf("Path = %q", req.Path)
	}
	if req.Version != "HTTP/1.1" {
		t.Errorf("Version = %q", req.Version)
	}
	if req.Host() != "localhost" {
		t.Errorf("Host() = %q", req.Host())
	}
	if len(req.Body) != 0 {
		t.Errorf("Body = %q, want empty", req.Body)
	}
	if req.Query == nil || len(req.Query) != 0 {
		t.Errorf("Query = %#v, want empty non-nil map", req.Query)
	}
	if req.Close {
		t.Error("Close = true, want false")
	}
	if !req.KeepAlive() {
		t.Error("KeepAlive() = false, want true")
	}
}

func TestHeadersAreCaseInsensitiveAndPreserveDuplicates(t *testing.T) {
	raw := "GET /hello HTTP/1.1\r\n" +
		"hOsT: localhost:8080\r\n" +
		"X-Test: one\r\n" +
		"x-test: two\r\n" +
		"X-Trim: \t spaced \t\r\n" +
		"\r\n"

	req := mustParse(t, raw)

	if got := req.Header("X-TEST"); got != "one" {
		t.Fatalf("Header() = %q, want one", got)
	}
	if got := req.HeaderValues("x-test"); len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("HeaderValues() = %#v", got)
	}
	if got := req.Header("X-Trim"); got != "spaced" {
		t.Fatalf("X-Trim = %q, want spaced", got)
	}
	if got := req.Host(); got != "localhost:8080" {
		t.Fatalf("Host() = %q", got)
	}
}

func TestQueryParsing(t *testing.T) {
	req := mustParse(t, "GET /greet?name=Sam%20Smith&tag=a&tag=b&plus=1+2 HTTP/1.1\r\nHost: x\r\n\r\n")

	if req.Path != "/greet" {
		t.Errorf("Path = %q", req.Path)
	}
	if req.RawQuery != "name=Sam%20Smith&tag=a&tag=b&plus=1+2" {
		t.Errorf("RawQuery = %q", req.RawQuery)
	}
	if got := req.Query.Get("name"); got != "Sam Smith" {
		t.Errorf("name = %q", got)
	}
	if got := req.Query["tag"]; len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("tag = %#v", got)
	}
	if got := req.Query.Get("plus"); got != "1 2" {
		t.Errorf("plus = %q", got)
	}
}

func TestPathRemainsPercentEncoded(t *testing.T) {
	req := mustParse(t, "GET /a%2Fb?x=%2F HTTP/1.1\r\nHost: x\r\n\r\n")
	if req.Path != "/a%2Fb" {
		t.Fatalf("Path = %q, want /a%%2Fb", req.Path)
	}
	if got := req.Query.Get("x"); got != "/" {
		t.Fatalf("x = %q, want /", got)
	}
}

func TestContentLengthBody(t *testing.T) {
	req := mustParse(t, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\nhello")
	if got := string(req.Body); got != "hello" {
		t.Fatalf("Body = %q, want hello", got)
	}
}

func TestContentLengthCountsBytes(t *testing.T) {
	body := string([]byte{0x00, 0x01, 0xff})
	req := mustParse(t, "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 3\r\n\r\n"+body)
	if !bytes.Equal(req.Body, []byte{0x00, 0x01, 0xff}) {
		t.Fatalf("Body = %v", req.Body)
	}
}

func TestValidContentLengthForms(t *testing.T) {
	tests := []struct {
		name    string
		headers string
	}{
		{"zero", "Content-Length: 0\r\n"},
		{"comma duplicate", "Content-Length: 5, 5\r\n"},
		{"leading zeros", "Content-Length: 0005\r\n"},
		{"duplicate lines", "Content-Length: 5\r\nContent-Length: 5\r\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := "POST /echo HTTP/1.1\r\nHost: x\r\n" + test.headers + "\r\nhello"
			if test.name == "zero" {
				raw = "POST /echo HTTP/1.1\r\nHost: x\r\n" + test.headers + "\r\n"
			}
			req, err := parseRaw(t, raw, DefaultLimits())
			if err != nil {
				t.Fatalf("ReadRequest() error = %v", err)
			}
			want := "hello"
			if test.name == "zero" {
				want = ""
			}
			if got := string(req.Body); got != want {
				t.Fatalf("Body = %q, want %q", got, want)
			}
		})
	}
}

func TestPipelinedRequestsKeepBufferedBytes(t *testing.T) {
	raw := "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\nhello" +
		"GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"

	reader := bufio.NewReader(strings.NewReader(raw))
	first, err := ReadRequest(reader, DefaultLimits())
	if err != nil {
		t.Fatalf("first ReadRequest() error = %v", err)
	}
	if string(first.Body) != "hello" {
		t.Fatalf("first body = %q", first.Body)
	}

	second, err := ReadRequest(reader, DefaultLimits())
	if err != nil {
		t.Fatalf("second ReadRequest() error = %v", err)
	}
	if second.Path != "/hello" {
		t.Fatalf("second path = %q", second.Path)
	}

	if _, err := ReadRequest(reader, DefaultLimits()); !errors.Is(err, io.EOF) {
		t.Fatalf("third ReadRequest() error = %v, want io.EOF", err)
	}
}

func TestConnectionTokens(t *testing.T) {
	tests := []struct {
		value string
		close bool
	}{
		{"close", true},
		{"CLOSE", true},
		{"keep-alive", false},
		{"close, foo", true},
		{"upgrade", false},
	}

	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			raw := "GET / HTTP/1.1\r\nHost: x\r\nConnection: " + test.value + "\r\n\r\n"
			req := mustParse(t, raw)
			if req.Close != test.close {
				t.Fatalf("Close = %v, want %v", req.Close, test.close)
			}
			if req.KeepAlive() == test.close {
				t.Fatalf("KeepAlive() = %v", req.KeepAlive())
			}
		})
	}
}

func TestInvalidConnectionTokens(t *testing.T) {
	for _, value := range []string{"", "clo se"} {
		raw := "GET / HTTP/1.1\r\nHost: x\r\nConnection: " + value + "\r\n\r\n"
		_, err := parseRaw(t, raw, DefaultLimits())
		requireStatus(t, err, 400)
	}
}

func TestHostValidation(t *testing.T) {
	valid := []string{
		"GET / HTTP/1.1\r\nhost: localhost\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: localhost:8080\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: [::1]:8080\r\n\r\n",
	}
	for _, raw := range valid {
		if _, err := parseRaw(t, raw, DefaultLimits()); err != nil {
			t.Errorf("valid Host rejected: %v", err)
		}
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"missing", "GET / HTTP/1.1\r\n\r\n"},
		{"duplicate", "GET / HTTP/1.1\r\nHost: a\r\nHost: b\r\n\r\n"},
		{"empty", "GET / HTTP/1.1\r\nHost: \r\n\r\n"},
		{"comma", "GET / HTTP/1.1\r\nHost: a,b\r\n\r\n"},
		{"space", "GET / HTTP/1.1\r\nHost: a b\r\n\r\n"},
		{"slash", "GET / HTTP/1.1\r\nHost: a/b\r\n\r\n"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRaw(t, test.raw, DefaultLimits())
			requireStatus(t, err, 400)
		})
	}
}

func TestMalformedRequestLines(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		status int
	}{
		{"empty line", "\r\nHost: x\r\n\r\n", 400},
		{"two parts", "GET /\r\nHost: x\r\n\r\n", 400},
		{"four parts", "GET / HTTP/1.1 extra\r\nHost: x\r\n\r\n", 400},
		{"double space", "GET  / HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"tab separator", "GET\t/ HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"bad method", "G@T / HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"absolute form", "GET http://example.com/ HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"asterisk form", "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"fragment", "GET /#x HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"bad escape", "GET /%zz HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"control char", "GET /a\x01b HTTP/1.1\r\nHost: x\r\n\r\n", 400},
		{"bare LF", "GET / HTTP/1.1\nHost: x\r\n\r\n", 400},
		{"HTTP/1.0", "GET / HTTP/1.0\r\nHost: x\r\n\r\n", 505},
		{"HTTP/2.0", "GET / HTTP/2.0\r\nHost: x\r\n\r\n", 505},
		{"HTTP/0.9", "GET / HTTP/0.9\r\nHost: x\r\n\r\n", 505},
		{"three digit minor", "GET / HTTP/1.10\r\nHost: x\r\n\r\n", 400},
		{"lowercase scheme", "GET / http/1.1\r\nHost: x\r\n\r\n", 400},
		{"non-numeric", "GET / HTTP/x.y\r\nHost: x\r\n\r\n", 400},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRaw(t, test.raw, DefaultLimits())
			requireStatus(t, err, test.status)
		})
	}
}

func TestMalformedHeaders(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"missing colon", "GET / HTTP/1.1\r\nHost localhost\r\n\r\n"},
		{"space before colon", "GET / HTTP/1.1\r\nHost : localhost\r\n\r\n"},
		{"invalid name", "GET / HTTP/1.1\r\nHost: localhost\r\nBad Header: x\r\n\r\n"},
		{"obs fold", "GET / HTTP/1.1\r\nHost: localhost\r\n folded\r\n\r\n"},
		{"NUL value", "GET / HTTP/1.1\r\nHost: localhost\r\nX-Test: a\x00b\r\n\r\n"},
		{"CR in value", "GET / HTTP/1.1\r\nHost: localhost\r\nX-Test: a\rb\r\n\r\n"},
		{"empty name", "GET / HTTP/1.1\r\nHost: localhost\r\n: value\r\n\r\n"},
		{"bare LF", "GET / HTTP/1.1\r\nHost: localhost\nX-Test: x\r\n\r\n"},
		{"missing final CRLF", "GET / HTTP/1.1\r\nHost: localhost\r\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRaw(t, test.raw, DefaultLimits())
			requireStatus(t, err, 400)
		})
	}
}

func TestHeaderSizeLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxHeaderBytes = 32

	raw := "GET / HTTP/1.1\r\nHost: x\r\nX-Long: " + strings.Repeat("a", 40) + "\r\n\r\n"
	_, err := parseRaw(t, raw, limits)
	requireStatus(t, err, 431)
}

func TestHeaderCountLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxHeaderCount = 2

	raw := "GET / HTTP/1.1\r\nHost: x\r\nX-A: 1\r\nX-B: 2\r\n\r\n"
	_, err := parseRaw(t, raw, limits)
	requireStatus(t, err, 431)
}

func TestRequestLineLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxRequestLine = 16

	raw := "GET /" + strings.Repeat("a", 20) + " HTTP/1.1\r\nHost: x\r\n\r\n"
	_, err := parseRaw(t, raw, limits)
	requireStatus(t, err, 414)
}

func TestInvalidContentLength(t *testing.T) {
	tests := []struct {
		name    string
		headers string
		body    string
		status  int
	}{
		{"non-numeric", "Content-Length: abc\r\n", "", 400},
		{"negative", "Content-Length: -1\r\n", "", 400},
		{"plus sign", "Content-Length: +1\r\n", "", 400},
		{"empty", "Content-Length: \r\n", "", 400},
		{"space inside", "Content-Length: 1 2\r\n", "", 400},
		{"comma conflict", "Content-Length: 1, 2\r\n", "", 400},
		{"line conflict", "Content-Length: 1\r\nContent-Length: 2\r\n", "", 400},
		{"overflow", "Content-Length: " + strings.Repeat("9", 30) + "\r\n", "", 400},
		{"short body", "Content-Length: 5\r\n", "hi", 400},
		{"missing body", "Content-Length: 5\r\n", "", 400},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := "POST /echo HTTP/1.1\r\nHost: x\r\n" + test.headers + "\r\n" + test.body
			_, err := parseRaw(t, raw, DefaultLimits())
			requireStatus(t, err, test.status)
		})
	}
}

func TestContentLengthLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxBodyBytes = 4

	raw := "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\nhello"
	_, err := parseRaw(t, raw, limits)
	requireStatus(t, err, 413)
}

func TestCleanEOF(t *testing.T) {
	_, err := parseRaw(t, "", DefaultLimits())
	if !errors.Is(err, io.EOF) {
		t.Fatalf("error = %v, want io.EOF", err)
	}
}

func TestIncompleteRequestLine(t *testing.T) {
	_, err := parseRaw(t, "GET /", DefaultLimits())
	requireStatus(t, err, 400)
}

func TestChunkedRequestWithOneByteReader(t *testing.T) {
	raw := "POST /echo HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n" +
		"4\r\nWiki\r\n0\r\n\r\n"

	reader := bufio.NewReaderSize(oneByteReader{reader: strings.NewReader(raw)}, 16)
	req, err := ReadRequest(reader, DefaultLimits())
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	if got := string(req.Body); got != "Wiki" {
		t.Fatalf("Body = %q, want Wiki", got)
	}
}

func TestReaderReturningDataWithEOF(t *testing.T) {
	raw := "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"
	req, err := ReadRequest(bufio.NewReader(&dataAndEOFReader{data: []byte(raw)}), DefaultLimits())
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	if req.Path != "/hello" {
		t.Fatalf("Path = %q", req.Path)
	}
}

type oneByteReader struct {
	reader io.Reader
}

func (r oneByteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return r.reader.Read(p)
}

type dataAndEOFReader struct {
	data []byte
}

func (r *dataAndEOFReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}
