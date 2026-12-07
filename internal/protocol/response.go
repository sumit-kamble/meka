package protocol

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
)

// Response is an HTTP/1.1 response produced by a handler. The writer computes
// framing headers itself, so Content-Length, Transfer-Encoding, and
// Connection values supplied by handlers are ignored.
type Response struct {
	StatusCode int
	Headers    Header
	Body       []byte
}

// NewResponse returns a response with the given status and body.
func NewResponse(status int, body []byte) *Response {
	return &Response{
		StatusCode: status,
		Headers:    NewHeader(),
		Body:       body,
	}
}

// Text returns a plain-text response.
func Text(status int, body string) *Response {
	response := NewResponse(status, []byte(body))
	response.Headers.Set("Content-Type", "text/plain; charset=utf-8")
	return response
}

// SetHeader sets a response header, initializing the header map if needed.
func (r *Response) SetHeader(name, value string) {
	if r.Headers == nil {
		r.Headers = NewHeader()
	}
	r.Headers.Set(name, value)
}

// WriteOptions controls response framing.
type WriteOptions struct {
	// KeepAlive selects Connection: keep-alive instead of Connection: close.
	KeepAlive bool
	// SuppressBody suppresses the body (used for responses to HEAD) while
	// still advertising the body length that GET would have returned.
	SuppressBody bool
}

// WriteResponse serializes resp to w. The complete header block is validated
// and built before any bytes are written, so an invalid response cannot emit a
// partially formed message or inject header lines.
func WriteResponse(w io.Writer, resp *Response, opts WriteOptions) error {
	if resp == nil {
		return fmt.Errorf("protocol: nil response")
	}
	if resp.StatusCode < 100 || resp.StatusCode > 599 {
		return fmt.Errorf("protocol: invalid status code %d", resp.StatusCode)
	}

	bodyAllowed := responseHasBody(resp.StatusCode)
	headers := NewHeader()

	for name, values := range resp.Headers {
		if !ValidFieldName(name) {
			return fmt.Errorf("protocol: invalid response header name %q", name)
		}
		canonical := CanonicalHeaderKey(name)
		if isHopByHop(canonical) {
			continue
		}
		for _, value := range values {
			if !ValidFieldValue(value) {
				return fmt.Errorf("protocol: invalid value for response header %q", name)
			}
			headers[canonical] = append(headers[canonical], value)
		}
	}

	if bodyAllowed {
		headers.Set("Content-Length", strconv.Itoa(len(resp.Body)))
	}
	if opts.KeepAlive {
		headers.Set("Connection", "keep-alive")
	} else {
		headers.Set("Connection", "close")
	}

	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %d %s\r\n", resp.StatusCode, StatusText(resp.StatusCode))
	for _, name := range headers.SortedNames() {
		for _, value := range headers[name] {
			head.WriteString(name)
			head.WriteString(": ")
			head.WriteString(value)
			head.WriteString("\r\n")
		}
	}
	head.WriteString("\r\n")

	if err := writeAll(w, head.Bytes()); err != nil {
		return err
	}
	if bodyAllowed && !opts.SuppressBody && len(resp.Body) > 0 {
		if err := writeAll(w, resp.Body); err != nil {
			return err
		}
	}
	return nil
}

func responseHasBody(status int) bool {
	if status >= 100 && status < 200 {
		return false
	}
	switch status {
	case StatusNoContent, StatusResetContent, StatusNotModified:
		return false
	default:
		return true
	}
}

func isHopByHop(name string) bool {
	switch name {
	case "Connection", "Content-Length", "Transfer-Encoding", "Trailer",
		"Keep-Alive", "Proxy-Connection", "Upgrade", "Te":
		return true
	default:
		return false
	}
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
