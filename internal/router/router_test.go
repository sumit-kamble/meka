package router

import (
	"net/url"
	"testing"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

func testRequest(method, path string) *parser.Request {
	return &parser.Request{
		Method:  method,
		Path:    path,
		Version: "HTTP/1.1",
		Query:   url.Values{},
	}
}

func TestServeMatchesRoute(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "hello")
	})

	response := rt.Serve(testRequest("GET", "/hello"))
	if response.StatusCode != protocol.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if got := string(response.Body); got != "hello" {
		t.Fatalf("body = %q", got)
	}
}

func TestServeUnknownPath(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "hello")
	})

	response := rt.Serve(testRequest("GET", "/missing"))
	if response.StatusCode != protocol.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.StatusCode)
	}
}

func TestServeMethodNotAllowed(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "hello")
	})

	response := rt.Serve(testRequest("POST", "/hello"))
	if response.StatusCode != protocol.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", response.StatusCode)
	}
	if got := response.Headers.Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", got)
	}
}

func TestAllowListsSortedRegisteredMethods(t *testing.T) {
	rt := New()
	handler := func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "ok")
	}
	rt.Handle("POST", "/echo", handler)
	rt.Handle("PUT", "/echo", handler)
	rt.Handle("DELETE", "/echo", handler)

	response := rt.Serve(testRequest("GET", "/echo"))
	if response.StatusCode != protocol.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", response.StatusCode)
	}
	if got := response.Headers.Get("Allow"); got != "DELETE, POST, PUT" {
		t.Fatalf("Allow = %q, want DELETE, POST, PUT", got)
	}
}

func TestUnsupportedMethod(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "hello")
	})

	response := rt.Serve(testRequest("PATCH", "/hello"))
	if response.StatusCode != protocol.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", response.StatusCode)
	}
}

func TestHEADFallsBackToGET(t *testing.T) {
	rt := New()
	calls := 0
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		calls++
		return protocol.Text(protocol.StatusOK, "hello")
	})

	response := rt.Serve(testRequest("HEAD", "/hello"))
	if response.StatusCode != protocol.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if calls != 1 {
		t.Fatalf("GET handler calls = %d, want 1", calls)
	}
}

func TestExplicitHEADHandlerWins(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "get")
	})
	rt.Handle("HEAD", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "head")
	})

	response := rt.Serve(testRequest("HEAD", "/hello"))
	if got := string(response.Body); got != "head" {
		t.Fatalf("body = %q, want head", got)
	}
}

func TestAllowDoesNotDuplicateHEAD(t *testing.T) {
	rt := New()
	handler := func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "ok")
	}
	rt.Handle("GET", "/hello", handler)
	rt.Handle("HEAD", "/hello", handler)

	response := rt.Serve(testRequest("POST", "/hello"))
	if got := response.Headers.Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", got)
	}
}

func TestQueryAvailableToHandler(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/greet", func(req *parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "Hello, "+req.Query.Get("name")+"!")
	})

	req := testRequest("GET", "/greet")
	req.Query.Set("name", "Sam")
	response := rt.Serve(req)

	if got := string(response.Body); got != "Hello, Sam!" {
		t.Fatalf("body = %q", got)
	}
}

func TestHandlerPanicReturns500(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/boom", func(*parser.Request) *protocol.Response {
		panic("boom")
	})

	response := rt.Serve(testRequest("GET", "/boom"))
	if response.StatusCode != protocol.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.StatusCode)
	}
}

func TestNilHandlerResponseReturns500(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/nil", func(*parser.Request) *protocol.Response {
		return nil
	})

	response := rt.Serve(testRequest("GET", "/nil"))
	if response.StatusCode != protocol.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.StatusCode)
	}
}

func TestNilRequestReturns500(t *testing.T) {
	rt := New()
	response := rt.Serve(nil)
	if response.StatusCode != protocol.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.StatusCode)
	}
}

func TestPathAndMethodAreCaseSensitive(t *testing.T) {
	rt := New()
	rt.Handle("GET", "/hello", func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "hello")
	})

	if response := rt.Serve(testRequest("GET", "/Hello")); response.StatusCode != protocol.StatusNotFound {
		t.Fatalf("path status = %d, want 404", response.StatusCode)
	}
	if response := rt.Serve(testRequest("get", "/hello")); response.StatusCode != protocol.StatusNotImplemented {
		t.Fatalf("method status = %d, want 501", response.StatusCode)
	}
}

func TestInvalidRegistrationsPanic(t *testing.T) {
	handler := func(*parser.Request) *protocol.Response {
		return protocol.Text(protocol.StatusOK, "ok")
	}

	tests := []struct {
		name string
		fn   func(*Router)
	}{
		{"unsupported method", func(rt *Router) { rt.Handle("PATCH", "/x", handler) }},
		{"empty path", func(rt *Router) { rt.Handle("GET", "", handler) }},
		{"relative path", func(rt *Router) { rt.Handle("GET", "x", handler) }},
		{"nil handler", func(rt *Router) { rt.Handle("GET", "/x", nil) }},
		{"duplicate route", func(rt *Router) {
			rt.Handle("GET", "/x", handler)
			rt.Handle("GET", "/x", handler)
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mustPanic(t, func() { test.fn(New()) })
		})
	}
}

func mustPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}
