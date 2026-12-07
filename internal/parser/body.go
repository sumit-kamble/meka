package parser

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/sumit-kamble/meka/internal/protocol"
)

func readChunkedBody(reader *bufio.Reader, limits Limits) ([]byte, error) {
	body := make([]byte, 0, 1024)

	for {
		line, err := readLine(reader, limits.MaxChunkLine)
		if err != nil {
			return nil, chunkLineError(err)
		}

		size, err := parseChunkSize(line)
		if err != nil {
			return nil, err
		}

		if size == 0 {
			if err := readTrailers(reader, limits); err != nil {
				return nil, err
			}
			return body, nil
		}

		if size > limits.MaxBodyBytes || int64(len(body)) > limits.MaxBodyBytes-size {
			return nil, newError(protocol.StatusContentTooLarge, "request body exceeds %d bytes", limits.MaxBodyBytes)
		}

		start := len(body)
		body = append(body, make([]byte, int(size))...)
		if _, err := io.ReadFull(reader, body[start:]); err != nil {
			return nil, incompleteBodyError(err)
		}
		if err := readChunkCRLF(reader); err != nil {
			return nil, err
		}
	}
}

func parseChunkSize(line string) (int64, error) {
	sizePart, extension, hasExtension := strings.Cut(line, ";")
	if sizePart == "" {
		return 0, newError(protocol.StatusBadRequest, "empty chunk size")
	}
	for i := 0; i < len(sizePart); i++ {
		if !isHexDigit(sizePart[i]) {
			return 0, newError(protocol.StatusBadRequest, "invalid chunk size %q", sizePart)
		}
	}

	size, err := strconv.ParseUint(sizePart, 16, 63)
	if err != nil {
		return 0, newError(protocol.StatusBadRequest, "invalid chunk size %q", sizePart)
	}
	if hasExtension && !validChunkExtension(extension) {
		return 0, newError(protocol.StatusBadRequest, "invalid chunk extension")
	}
	return int64(size), nil
}

func validChunkExtension(extension string) bool {
	for i := 0; i < len(extension); i++ {
		c := extension[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func readChunkCRLF(reader *bufio.Reader) error {
	var delimiter [2]byte
	if _, err := io.ReadFull(reader, delimiter[:]); err != nil {
		return incompleteBodyError(err)
	}
	if delimiter[0] != '\r' || delimiter[1] != '\n' {
		return newError(protocol.StatusBadRequest, "invalid chunk delimiter")
	}
	return nil
}

func readTrailers(reader *bufio.Reader, limits Limits) error {
	remaining := limits.MaxTrailerBytes
	count := 0

	for {
		if remaining < 2 {
			return newError(protocol.StatusRequestHeaderFieldsTooLarge, "trailer section exceeds %d bytes", limits.MaxTrailerBytes)
		}

		line, err := readLine(reader, remaining)
		if err != nil {
			return trailerLineError(err)
		}
		remaining -= len(line) + 2

		if line == "" {
			return nil
		}

		count++
		if count > limits.MaxTrailerCount {
			return newError(protocol.StatusRequestHeaderFieldsTooLarge, "too many trailer fields (max %d)", limits.MaxTrailerCount)
		}
		if line[0] == ' ' || line[0] == '\t' {
			return newError(protocol.StatusBadRequest, "obsolete trailer line folding is not supported")
		}

		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return newError(protocol.StatusBadRequest, "malformed trailer line")
		}
		if !protocol.ValidFieldName(name) {
			return newError(protocol.StatusBadRequest, "invalid trailer field name %q", name)
		}
		value = strings.Trim(value, " \t")
		if !protocol.ValidFieldValue(value) {
			return newError(protocol.StatusBadRequest, "invalid value for trailer %q", name)
		}
		if forbiddenTrailer(name) {
			return newError(protocol.StatusBadRequest, "forbidden trailer field %q", name)
		}
	}
}

func forbiddenTrailer(name string) bool {
	switch protocol.CanonicalHeaderKey(name) {
	case "Content-Length", "Transfer-Encoding", "Host", "Trailer",
		"Connection", "Keep-Alive", "Proxy-Connection", "Upgrade", "Te":
		return true
	default:
		return false
	}
}

func isHexDigit(c byte) bool {
	return isDigit(c) || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func chunkLineError(err error) error {
	switch {
	case errors.Is(err, errLineTooLong):
		return newError(protocol.StatusBadRequest, "chunk-size line is too long")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return newError(protocol.StatusBadRequest, "unexpected EOF in chunked body")
	case errors.Is(err, errBadLineEnding):
		return newError(protocol.StatusBadRequest, "chunk-size line must end with CRLF")
	default:
		return err
	}
}

func trailerLineError(err error) error {
	switch {
	case errors.Is(err, errLineTooLong):
		return newError(protocol.StatusRequestHeaderFieldsTooLarge, "trailer line is too long")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return newError(protocol.StatusBadRequest, "unexpected EOF in trailer section")
	case errors.Is(err, errBadLineEnding):
		return newError(protocol.StatusBadRequest, "trailer line must end with CRLF")
	default:
		return err
	}
}
