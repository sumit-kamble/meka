package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriteTextResponse(t *testing.T) {
	var buf bytes.Buffer
	response := Text(StatusOK, "Hello World")

	if err := WriteResponse(&buf, response, WriteOptions{KeepAlive: true}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: keep-alive\r\n" +
		"Content-Length: 11\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Hello World"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestWriteCloseResponse(t *testing.T) {
	var buf bytes.Buffer
	response := Text(StatusOK, "Hello World")

	if err := WriteResponse(&buf, response, WriteOptions{KeepAlive: false}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: close\r\n" +
		"Content-Length: 11\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Hello World"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestContentLengthCountsBytes(t *testing.T) {
	var buf bytes.Buffer
	body := []byte("héllo")
	response := NewResponse(StatusOK, body)

	if err := WriteResponse(&buf, response, WriteOptions{KeepAlive: false}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: close\r\n" +
		"Content-Length: 6\r\n" +
		"\r\n" +
		"héllo"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestNoBodyStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   string
	}{
		{"100", StatusContinue, "HTTP/1.1 100 Continue\r\nConnection: close\r\n\r\n"},
		{"204", StatusNoContent, "HTTP/1.1 204 No Content\r\nConnection: keep-alive\r\n\r\n"},
		{"205", StatusResetContent, "HTTP/1.1 205 Reset Content\r\nConnection: close\r\n\r\n"},
		{"304", StatusNotModified, "HTTP/1.1 304 Not Modified\r\nConnection: close\r\n\r\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			response := NewResponse(test.status, []byte("must not be sent"))
			options := WriteOptions{KeepAlive: test.status == StatusNoContent}

			if err := WriteResponse(&buf, response, options); err != nil {
				t.Fatalf("WriteResponse() error = %v", err)
			}
			if got := buf.String(); got != test.want {
				t.Fatalf("response mismatch\n got: %q\nwant: %q", got, test.want)
			}
		})
	}
}

func TestHeadSuppressesBodyButKeepsLength(t *testing.T) {
	var buf bytes.Buffer
	response := Text(StatusOK, "Hello World")

	options := WriteOptions{KeepAlive: true, SuppressBody: true}
	if err := WriteResponse(&buf, response, options); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: keep-alive\r\n" +
		"Content-Length: 11\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestDuplicateResponseHeaders(t *testing.T) {
	var buf bytes.Buffer
	response := NewResponse(StatusOK, []byte("ok"))
	response.Headers.Add("X-Multi", "a")
	response.Headers.Add("x-multi", "b")
	response.Headers.Set("X-Empty", "")

	if err := WriteResponse(&buf, response, WriteOptions{KeepAlive: true}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: keep-alive\r\n" +
		"Content-Length: 2\r\n" +
		"X-Empty: \r\n" +
		"X-Multi: a\r\n" +
		"X-Multi: b\r\n" +
		"\r\n" +
		"ok"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestWriterOverridesFramingHeaders(t *testing.T) {
	var buf bytes.Buffer
	response := NewResponse(StatusOK, []byte("abc"))
	response.Headers.Set("Content-Length", "999")
	response.Headers.Set("Transfer-Encoding", "chunked")
	response.Headers.Set("Connection", "close")

	if err := WriteResponse(&buf, response, WriteOptions{KeepAlive: true}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	want := "HTTP/1.1 200 OK\r\n" +
		"Connection: keep-alive\r\n" +
		"Content-Length: 3\r\n" +
		"\r\n" +
		"abc"
	if got := buf.String(); got != want {
		t.Fatalf("response mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestWriterRejectsHeaderInjection(t *testing.T) {
	var buf bytes.Buffer
	response := NewResponse(StatusOK, []byte("ok"))
	response.Headers.Set("X-Bad", "value\r\nInjected: yes")

	err := WriteResponse(&buf, response, WriteOptions{})
	if err == nil {
		t.Fatal("WriteResponse() error = nil, want error")
	}
	if buf.Len() != 0 {
		t.Fatalf("wrote %q before rejecting response", buf.String())
	}
}

func TestWriterRejectsInvalidHeaderName(t *testing.T) {
	var buf bytes.Buffer
	response := NewResponse(StatusOK, nil)
	response.Headers["Bad Header"] = []string{"value"}

	if err := WriteResponse(&buf, response, WriteOptions{}); err == nil {
		t.Fatal("WriteResponse() error = nil, want error")
	}
	if buf.Len() != 0 {
		t.Fatalf("wrote %q before rejecting response", buf.String())
	}
}

func TestWriterRejectsInvalidStatus(t *testing.T) {
	for _, status := range []int{0, 99, 600} {
		var buf bytes.Buffer
		if err := WriteResponse(&buf, NewResponse(status, nil), WriteOptions{}); err == nil {
			t.Errorf("status %d: WriteResponse() error = nil, want error", status)
		}
	}
}

func TestWriterRejectsNilResponse(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteResponse(&buf, nil, WriteOptions{}); err == nil {
		t.Fatal("WriteResponse(nil) error = nil, want error")
	}
}

func TestWriteResponseHandlesShortWrites(t *testing.T) {
	writer := &oneByteWriter{}
	response := Text(StatusOK, "Hello World")

	if err := WriteResponse(writer, response, WriteOptions{KeepAlive: true}); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}

	if got := writer.buf.String(); !strings.Contains(got, "Hello World") {
		t.Fatalf("short writer output = %q", got)
	}
	if got := writer.buf.Len(); got != len("HTTP/1.1 200 OK\r\nConnection: keep-alive\r\nContent-Length: 11\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello World") {
		t.Fatalf("short writer wrote %d bytes", got)
	}
}

func TestStatusText(t *testing.T) {
	tests := map[int]string{
		200: "OK",
		204: "No Content",
		404: "Not Found",
		413: "Content Too Large",
		414: "URI Too Long",
		431: "Request Header Fields Too Large",
		505: "HTTP Version Not Supported",
		599: "Unknown Status",
	}
	for code, want := range tests {
		if got := StatusText(code); got != want {
			t.Errorf("StatusText(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestSetHeaderInitializesMap(t *testing.T) {
	response := &Response{StatusCode: StatusOK}
	response.SetHeader("X-Test", "value")

	if got := response.Headers.Get("X-Test"); got != "value" {
		t.Fatalf("Get() = %q, want value", got)
	}
}

type oneByteWriter struct {
	buf bytes.Buffer
}

func (w *oneByteWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.buf.WriteByte(p[0])
	return 1, nil
}
