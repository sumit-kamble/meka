// Package protocol contains the wire-level HTTP/1.1 primitives shared by the
// parser, router, and response writer: headers, status phrases, and response
// serialization.
package protocol

import (
	"sort"
	"strings"
)

// Header is a case-insensitive collection of HTTP field values. Keys are
// canonicalized with CanonicalHeaderKey, and duplicate field lines are kept in
// order as multiple values.
type Header map[string][]string

// NewHeader returns an initialized empty Header.
func NewHeader() Header {
	return make(Header)
}

// CanonicalHeaderKey canonicalizes a field name in the same style as Go's
// textproto package: the first letter and every letter following a hyphen is
// upper case, and all other letters are lower case.
func CanonicalHeaderKey(name string) string {
	key := []byte(name)
	upper := true
	for i, c := range key {
		switch {
		case upper && 'a' <= c && c <= 'z':
			key[i] = c - ('a' - 'A')
		case !upper && 'A' <= c && c <= 'Z':
			key[i] = c + ('a' - 'A')
		}
		upper = c == '-'
	}
	return string(key)
}

// Add appends a value for name without replacing existing values.
func (h Header) Add(name, value string) {
	key := CanonicalHeaderKey(name)
	h[key] = append(h[key], value)
}

// Set replaces all existing values for name with value.
func (h Header) Set(name, value string) {
	h.Del(name)
	h.Add(name, value)
}

// Get returns the first value for name, or an empty string.
func (h Header) Get(name string) string {
	key := CanonicalHeaderKey(name)
	if values, ok := h[key]; ok && len(values) > 0 {
		return values[0]
	}
	// Be tolerant of headers built directly with a non-canonical key.
	for existing, values := range h {
		if strings.EqualFold(existing, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// Values returns all values for name in insertion order.
func (h Header) Values(name string) []string {
	key := CanonicalHeaderKey(name)
	if values, ok := h[key]; ok {
		return values
	}
	for existing, values := range h {
		if strings.EqualFold(existing, name) {
			return values
		}
	}
	return nil
}

// Del removes all values for name.
func (h Header) Del(name string) {
	key := CanonicalHeaderKey(name)
	delete(h, key)
	for existing := range h {
		if strings.EqualFold(existing, name) {
			delete(h, existing)
		}
	}
}

// Clone returns an independent copy of h.
func (h Header) Clone() Header {
	clone := make(Header, len(h))
	for name, values := range h {
		clone[name] = append([]string(nil), values...)
	}
	return clone
}

// SortedNames returns all field names in sorted order.
func (h Header) SortedNames() []string {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ValidToken reports whether s is a non-empty HTTP token, as used by methods,
// field names, and connection options.
func ValidToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

// ValidFieldName reports whether name is a valid HTTP field name.
func ValidFieldName(name string) bool {
	return ValidToken(name)
}

// ValidFieldValue reports whether value is safe to emit in a field line. It
// allows HTAB, visible ASCII, and obs-text (0x80-0xFF), but rejects CR, LF,
// NUL, and other control characters.
func ValidFieldValue(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}
