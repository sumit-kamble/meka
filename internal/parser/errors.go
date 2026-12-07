package parser

import "fmt"

// Error is a request parse failure that maps to an HTTP status code.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("http parse error (%d): %s", e.Status, e.Message)
}

func newError(status int, format string, args ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}
