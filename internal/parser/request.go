package parser

import (
	"net/url"

	"github.com/sumit-kamble/meka/internal/protocol"
)

// Request is a parsed HTTP/1.1 request. Path is the raw, still
// percent-encoded path used for routing; Query holds decoded query values.
type Request struct {
	Method   string
	Target   string
	Path     string
	RawQuery string
	Version  string
	Headers  protocol.Header
	Body     []byte
	Query    url.Values

	// Close reports whether the client asked for the connection to close.
	Close bool
}

// Header returns the first value for name.
func (r *Request) Header(name string) string {
	return r.Headers.Get(name)
}

// HeaderValues returns all values for name.
func (r *Request) HeaderValues(name string) []string {
	return r.Headers.Values(name)
}

// Host returns the validated Host header value.
func (r *Request) Host() string {
	return r.Headers.Get("Host")
}

// KeepAlive reports whether the connection should remain open after this
// request. Only HTTP/1.1 is accepted, so persistence is the default.
func (r *Request) KeepAlive() bool {
	return !r.Close
}
