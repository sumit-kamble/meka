package parser

import (
	"bufio"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/sumit-kamble/meka/internal/protocol"
)

// Limits bounds the resources a single request may consume.
type Limits struct {
	// MaxRequestLine is the maximum request-line length in bytes, including
	// the terminating CRLF.
	MaxRequestLine int
	// MaxHeaderBytes is the maximum size of the header section in bytes,
	// including CRLFs.
	MaxHeaderBytes int
	// MaxHeaderCount is the maximum number of header field lines.
	MaxHeaderCount int
	// MaxBodyBytes is the maximum decoded request body size in bytes.
	MaxBodyBytes int64
	// MaxChunkLine is the maximum chunk-size line length in bytes.
	MaxChunkLine int
	// MaxTrailerBytes is the maximum size of the trailer section in bytes.
	MaxTrailerBytes int
	// MaxTrailerCount is the maximum number of trailer field lines.
	MaxTrailerCount int
}

// DefaultLimits returns conservative request limits.
func DefaultLimits() Limits {
	return Limits{
		MaxRequestLine:  8 << 10,
		MaxHeaderBytes:  8 << 10,
		MaxHeaderCount:  100,
		MaxBodyBytes:    1 << 20,
		MaxChunkLine:    4 << 10,
		MaxTrailerBytes: 8 << 10,
		MaxTrailerCount: 100,
	}
}

func (l Limits) withDefaults() Limits {
	defaults := DefaultLimits()
	if l.MaxRequestLine <= 0 {
		l.MaxRequestLine = defaults.MaxRequestLine
	}
	if l.MaxHeaderBytes <= 0 {
		l.MaxHeaderBytes = defaults.MaxHeaderBytes
	}
	if l.MaxHeaderCount <= 0 {
		l.MaxHeaderCount = defaults.MaxHeaderCount
	}
	if l.MaxBodyBytes <= 0 {
		l.MaxBodyBytes = defaults.MaxBodyBytes
	}
	if l.MaxChunkLine <= 0 {
		l.MaxChunkLine = defaults.MaxChunkLine
	}
	if l.MaxTrailerBytes <= 0 {
		l.MaxTrailerBytes = defaults.MaxTrailerBytes
	}
	if l.MaxTrailerCount <= 0 {
		l.MaxTrailerCount = defaults.MaxTrailerCount
	}
	return l
}

// ReadRequest parses one request from reader. Bytes after the request body
// remain buffered for the next call. A clean EOF before any request bytes is
// returned as io.EOF; malformed input is returned as *Error with a status.
func ReadRequest(reader *bufio.Reader, limits Limits) (*Request, error) {
	limits = limits.withDefaults()

	line, err := readLine(reader, limits.MaxRequestLine)
	if err != nil {
		return nil, requestLineError(err)
	}

	method, target, version, err := parseRequestLine(line)
	if err != nil {
		return nil, err
	}

	path, rawQuery, query, err := parseTarget(target)
	if err != nil {
		return nil, err
	}

	headers, err := readHeaders(reader, limits)
	if err != nil {
		return nil, err
	}

	if err := validateHost(headers); err != nil {
		return nil, err
	}

	closeConn, err := parseConnection(headers.Values("Connection"))
	if err != nil {
		return nil, err
	}

	transferValues := headers.Values("Transfer-Encoding")
	lengthValues := headers.Values("Content-Length")
	if len(transferValues) > 0 && len(lengthValues) > 0 {
		return nil, newError(protocol.StatusBadRequest, "both Transfer-Encoding and Content-Length are present")
	}

	var body []byte
	switch {
	case len(transferValues) > 0:
		if err := validateTransferEncoding(transferValues); err != nil {
			return nil, err
		}
		body, err = readChunkedBody(reader, limits)
		if err != nil {
			return nil, err
		}
	case len(lengthValues) > 0:
		length, err := parseContentLength(lengthValues, limits.MaxBodyBytes)
		if err != nil {
			return nil, err
		}
		body = make([]byte, int(length))
		if length > 0 {
			if _, err := io.ReadFull(reader, body); err != nil {
				return nil, incompleteBodyError(err)
			}
		}
	}

	return &Request{
		Method:   method,
		Target:   target,
		Path:     path,
		RawQuery: rawQuery,
		Version:  version,
		Headers:  headers,
		Body:     body,
		Query:    query,
		Close:    closeConn,
	}, nil
}

func parseRequestLine(line string) (method, target, version string, err error) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 {
		return "", "", "", newError(protocol.StatusBadRequest, "malformed request line")
	}

	method, target, version = parts[0], parts[1], parts[2]
	if !protocol.ValidToken(method) {
		return "", "", "", newError(protocol.StatusBadRequest, "invalid method token")
	}
	if err := validateVersion(version); err != nil {
		return "", "", "", err
	}
	return method, target, version, nil
}

func validateVersion(version string) error {
	if !validVersionSyntax(version) {
		return newError(protocol.StatusBadRequest, "malformed HTTP version")
	}
	if version != "HTTP/1.1" {
		return newError(protocol.StatusHTTPVersionNotSupported, "unsupported HTTP version %q", version)
	}
	return nil
}

func validVersionSyntax(version string) bool {
	if !strings.HasPrefix(version, "HTTP/") {
		return false
	}
	rest := version[len("HTTP/"):]
	return len(rest) == 3 && isDigit(rest[0]) && rest[1] == '.' && isDigit(rest[2])
}

func parseTarget(target string) (path, rawQuery string, query url.Values, err error) {
	if target == "" || target[0] != '/' {
		return "", "", nil, newError(protocol.StatusBadRequest, "request target must be origin-form")
	}
	for i := 0; i < len(target); i++ {
		c := target[i]
		if c <= 0x20 || c == 0x7f || c == '#' {
			return "", "", nil, newError(protocol.StatusBadRequest, "invalid character in request target")
		}
	}
	if _, err := url.ParseRequestURI(target); err != nil {
		return "", "", nil, newError(protocol.StatusBadRequest, "invalid request target: %v", err)
	}

	path, rawQuery, _ = strings.Cut(target, "?")
	query, err = url.ParseQuery(rawQuery)
	if err != nil {
		return "", "", nil, newError(protocol.StatusBadRequest, "invalid query string: %v", err)
	}
	return path, rawQuery, query, nil
}

func readHeaders(reader *bufio.Reader, limits Limits) (protocol.Header, error) {
	headers := make(protocol.Header)
	remaining := limits.MaxHeaderBytes
	count := 0

	for {
		if remaining < 2 {
			return nil, newError(protocol.StatusRequestHeaderFieldsTooLarge, "header section exceeds %d bytes", limits.MaxHeaderBytes)
		}

		line, err := readLine(reader, remaining)
		if err != nil {
			return nil, headerLineError(err)
		}
		remaining -= len(line) + 2

		if line == "" {
			return headers, nil
		}

		count++
		if count > limits.MaxHeaderCount {
			return nil, newError(protocol.StatusRequestHeaderFieldsTooLarge, "too many header fields (max %d)", limits.MaxHeaderCount)
		}
		if line[0] == ' ' || line[0] == '\t' {
			return nil, newError(protocol.StatusBadRequest, "obsolete header line folding is not supported")
		}

		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, newError(protocol.StatusBadRequest, "malformed header line")
		}
		if !protocol.ValidFieldName(name) {
			return nil, newError(protocol.StatusBadRequest, "invalid header field name %q", name)
		}

		value = strings.Trim(value, " \t")
		if !protocol.ValidFieldValue(value) {
			return nil, newError(protocol.StatusBadRequest, "invalid value for header %q", name)
		}
		headers.Add(name, value)
	}
}

func validateHost(headers protocol.Header) error {
	hosts := headers.Values("Host")
	if len(hosts) != 1 {
		return newError(protocol.StatusBadRequest, "exactly one Host header is required")
	}
	if !validHost(hosts[0]) {
		return newError(protocol.StatusBadRequest, "invalid Host header")
	}
	return nil
}

func validHost(host string) bool {
	if host == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c == 0x7f {
			return false
		}
		switch c {
		case '/', '\\', '?', '#', '@', ',':
			return false
		}
	}
	return true
}

func parseConnection(values []string) (bool, error) {
	closeConn := false
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.Trim(part, " \t")
			if part == "" {
				return false, newError(protocol.StatusBadRequest, "empty Connection option")
			}
			if !protocol.ValidToken(part) {
				return false, newError(protocol.StatusBadRequest, "invalid Connection option %q", part)
			}
			if strings.EqualFold(part, "close") {
				closeConn = true
			}
		}
	}
	return closeConn, nil
}

func parseContentLength(values []string, max int64) (int64, error) {
	declared := int64(-1)
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.Trim(part, " \t")
			if part == "" {
				return 0, newError(protocol.StatusBadRequest, "empty Content-Length")
			}
			for i := 0; i < len(part); i++ {
				if !isDigit(part[i]) {
					return 0, newError(protocol.StatusBadRequest, "invalid Content-Length %q", part)
				}
			}
			length, err := strconv.ParseInt(part, 10, 64)
			if err != nil {
				return 0, newError(protocol.StatusBadRequest, "invalid Content-Length %q", part)
			}
			if declared == -1 {
				declared = length
			} else if declared != length {
				return 0, newError(protocol.StatusBadRequest, "conflicting Content-Length values")
			}
		}
	}
	if declared < 0 {
		return 0, nil
	}
	if declared > max {
		return 0, newError(protocol.StatusContentTooLarge, "request body exceeds %d bytes", max)
	}
	return declared, nil
}

func validateTransferEncoding(values []string) error {
	var codings []string
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.Trim(part, " \t")
			if part == "" {
				return newError(protocol.StatusBadRequest, "empty transfer coding")
			}
			if !protocol.ValidToken(part) {
				return newError(protocol.StatusNotImplemented, "unsupported transfer coding %q", part)
			}
			codings = append(codings, strings.ToLower(part))
		}
	}
	if len(codings) == 0 {
		return nil
	}

	if codings[len(codings)-1] != "chunked" {
		for _, coding := range codings {
			if coding == "chunked" {
				return newError(protocol.StatusBadRequest, "chunked must be the final transfer coding")
			}
		}
		return newError(protocol.StatusNotImplemented, "unsupported transfer coding %q", codings[len(codings)-1])
	}

	for i, coding := range codings {
		if coding == "chunked" {
			if i != len(codings)-1 {
				return newError(protocol.StatusBadRequest, "chunked must appear exactly once and last")
			}
			continue
		}
		return newError(protocol.StatusNotImplemented, "unsupported transfer coding %q", coding)
	}
	return nil
}

func isDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

var (
	errLineTooLong   = errors.New("line too long")
	errBadLineEnding = errors.New("line must end with CRLF")
)

// readLine reads through LF and requires the line to end in CRLF. The limit
// includes the terminating CRLF.
func readLine(reader *bufio.Reader, limit int) (string, error) {
	if limit < 2 {
		return "", errLineTooLong
	}

	line := make([]byte, 0, min(limit, 256))
	for {
		c, err := reader.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(line) == 0 {
					return "", io.EOF
				}
				return "", io.ErrUnexpectedEOF
			}
			return "", err
		}

		line = append(line, c)
		if len(line) > limit {
			return "", errLineTooLong
		}
		if c == '\n' {
			break
		}
	}

	if len(line) < 2 || line[len(line)-2] != '\r' {
		return "", errBadLineEnding
	}
	return string(line[:len(line)-2]), nil
}

func requestLineError(err error) error {
	switch {
	case errors.Is(err, io.EOF):
		return io.EOF
	case errors.Is(err, errLineTooLong):
		return newError(protocol.StatusURITooLong, "request line is too long")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return newError(protocol.StatusBadRequest, "unexpected EOF in request line")
	case errors.Is(err, errBadLineEnding):
		return newError(protocol.StatusBadRequest, "request line must end with CRLF")
	default:
		return err
	}
}

func headerLineError(err error) error {
	switch {
	case errors.Is(err, errLineTooLong):
		return newError(protocol.StatusRequestHeaderFieldsTooLarge, "header line is too long")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return newError(protocol.StatusBadRequest, "unexpected EOF in header section")
	case errors.Is(err, errBadLineEnding):
		return newError(protocol.StatusBadRequest, "header line must end with CRLF")
	default:
		return err
	}
}

func incompleteBodyError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return newError(protocol.StatusBadRequest, "incomplete request body")
	}
	return err
}
