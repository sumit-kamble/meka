package parser

import (
	"bufio"
	"strings"
	"testing"
)

func chunkedRequest(body string) string {
	return "POST /echo HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n" + body
}

func TestChunkedBody(t *testing.T) {
	raw := chunkedRequest("4\r\nWiki\r\n5\r\npedia\r\n0\r\nX-Trailer: ok\r\n\r\n")
	req := mustParse(t, raw)

	if got := string(req.Body); got != "Wikipedia" {
		t.Fatalf("Body = %q, want Wikipedia", got)
	}
}

func TestChunkedBodyWithExtensions(t *testing.T) {
	raw := chunkedRequest("4;foo=bar\r\nWiki\r\n0;end\r\n\r\n")
	req := mustParse(t, raw)

	if got := string(req.Body); got != "Wiki" {
		t.Fatalf("Body = %q, want Wiki", got)
	}
}

func TestChunkedBodyUppercaseHex(t *testing.T) {
	raw := chunkedRequest("A\r\n0123456789\r\n0\r\n\r\n")
	req := mustParse(t, raw)

	if got := string(req.Body); got != "0123456789" {
		t.Fatalf("Body = %q", got)
	}
}

func TestChunkedBodyEmpty(t *testing.T) {
	req := mustParse(t, chunkedRequest("0\r\n\r\n"))
	if len(req.Body) != 0 {
		t.Fatalf("Body = %q, want empty", req.Body)
	}
}

func TestTransferEncodingIsCaseInsensitive(t *testing.T) {
	raw := "POST /echo HTTP/1.1\r\nHost: x\r\ntransfer-encoding: Chunked\r\n\r\n4\r\nWiki\r\n0\r\n\r\n"
	req := mustParse(t, raw)

	if got := string(req.Body); got != "Wiki" {
		t.Fatalf("Body = %q, want Wiki", got)
	}
}

func TestChunkedPipelining(t *testing.T) {
	raw := chunkedRequest("4\r\nWiki\r\n0\r\n\r\n") + "GET /hello HTTP/1.1\r\nHost: x\r\n\r\n"
	reader := bufio.NewReader(strings.NewReader(raw))

	first, err := ReadRequest(reader, DefaultLimits())
	if err != nil {
		t.Fatalf("first ReadRequest() error = %v", err)
	}
	if got := string(first.Body); got != "Wiki" {
		t.Fatalf("first body = %q", got)
	}

	second, err := ReadRequest(reader, DefaultLimits())
	if err != nil {
		t.Fatalf("second ReadRequest() error = %v", err)
	}
	if second.Path != "/hello" {
		t.Fatalf("second path = %q", second.Path)
	}
}

func TestTransferEncodingConflicts(t *testing.T) {
	tests := []struct {
		name   string
		header string
		body   string
		status int
	}{
		{"gzip", "Transfer-Encoding: gzip\r\n", "", 501},
		{"identity", "Transfer-Encoding: identity\r\n", "", 501},
		{"gzip then chunked", "Transfer-Encoding: gzip, chunked\r\n", "0\r\n\r\n", 501},
		{"chunked then gzip", "Transfer-Encoding: chunked, gzip\r\n", "", 400},
		{"duplicate chunked", "Transfer-Encoding: chunked, chunked\r\n", "", 400},
		{"chunked parameter", "Transfer-Encoding: chunked;foo\r\n", "", 501},
		{"empty", "Transfer-Encoding: \r\n", "", 400},
		{"with content length", "Transfer-Encoding: chunked\r\nContent-Length: 0\r\n", "", 400},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := "POST /echo HTTP/1.1\r\nHost: x\r\n" + test.header + "\r\n" + test.body
			_, err := parseRaw(t, raw, DefaultLimits())
			requireStatus(t, err, test.status)
		})
	}
}

func TestMalformedChunkedBody(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"invalid size", "Z\r\n"},
		{"negative size", "-1\r\n"},
		{"empty size", "\r\n"},
		{"bad delimiter", "4\r\nWikiX\r\n0\r\n\r\n"},
		{"LF delimiter", "4\r\nWiki\n0\r\n\r\n"},
		{"truncated data", "4\r\nWi"},
		{"missing trailers terminator", "0\r\n"},
		{"malformed trailer", "0\r\nBadTrailer\r\n\r\n"},
		{"trailer content length", "0\r\nContent-Length: 0\r\n\r\n"},
		{"trailer transfer encoding", "0\r\nTransfer-Encoding: chunked\r\n\r\n"},
		{"trailer host", "0\r\nHost: x\r\n\r\n"},
		{"control in extension", "1;bad\x01ext\r\nx\r\n0\r\n\r\n"},
		{"space in size", "4 ;x\r\nWiki\r\n0\r\n\r\n"},
		{"size overflow", strings.Repeat("F", 20) + "\r\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseRaw(t, chunkedRequest(test.body), DefaultLimits())
			requireStatus(t, err, 400)
		})
	}
}

func TestChunkedBodyLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxBodyBytes = 4

	_, err := parseRaw(t, chunkedRequest("5\r\nhello\r\n0\r\n\r\n"), limits)
	requireStatus(t, err, 413)
}

func TestChunkedCumulativeBodyLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxBodyBytes = 4

	_, err := parseRaw(t, chunkedRequest("3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n"), limits)
	requireStatus(t, err, 413)
}

func TestChunkSizeLineLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxChunkLine = 8

	_, err := parseRaw(t, chunkedRequest("00000001\r\nx\r\n0\r\n\r\n"), limits)
	requireStatus(t, err, 400)
}

func TestTrailerSizeLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxTrailerBytes = 8

	_, err := parseRaw(t, chunkedRequest("0\r\nX: aaaaaaaaaa\r\n\r\n"), limits)
	requireStatus(t, err, 431)
}

func TestTrailerCountLimit(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxTrailerCount = 1

	_, err := parseRaw(t, chunkedRequest("0\r\nX-A: 1\r\nX-B: 2\r\n\r\n"), limits)
	requireStatus(t, err, 431)
}
