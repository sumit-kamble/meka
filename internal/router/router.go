// Package router provides exact-path HTTP method routing.
package router

import (
	"sort"
	"strings"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

// Handler produces a response for a parsed request.
type Handler func(*parser.Request) *protocol.Response

var supportedMethods = map[string]bool{
	"GET":    true,
	"HEAD":   true,
	"POST":   true,
	"PUT":    true,
	"DELETE": true,
}

// Router maps exact paths and methods to handlers.
type Router struct {
	routes map[string]map[string]Handler
}

// New returns an empty router.
func New() *Router {
	return &Router{routes: make(map[string]map[string]Handler)}
}

// Handle registers a handler for method and path. Registration is intended to
// happen during startup; duplicate or unsupported registrations panic.
func (r *Router) Handle(method, path string, handler Handler) {
	if !supportedMethods[method] {
		panic("router: unsupported method " + method)
	}
	if path == "" || path[0] != '/' {
		panic("router: path must start with /")
	}
	if handler == nil {
		panic("router: nil handler")
	}

	methods := r.routes[path]
	if methods == nil {
		methods = make(map[string]Handler)
		r.routes[path] = methods
	}
	if _, exists := methods[method]; exists {
		panic("router: duplicate route " + method + " " + path)
	}
	methods[method] = handler
}

// Serve dispatches req. HEAD falls back to the GET handler when no explicit
// HEAD handler is registered.
func (r *Router) Serve(req *parser.Request) *protocol.Response {
	if req == nil {
		return protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
	}
	if !supportedMethods[req.Method] {
		return protocol.Text(protocol.StatusNotImplemented, "Not Implemented\n")
	}

	methods := r.routes[req.Path]
	if methods == nil {
		return protocol.Text(protocol.StatusNotFound, "Not Found\n")
	}

	handler := methods[req.Method]
	if handler == nil && req.Method == "HEAD" {
		handler = methods["GET"]
	}
	if handler == nil {
		response := protocol.Text(protocol.StatusMethodNotAllowed, "Method Not Allowed\n")
		response.SetHeader("Allow", strings.Join(allowMethods(methods), ", "))
		return response
	}

	return callHandler(handler, req)
}

func callHandler(handler Handler, req *parser.Request) (response *protocol.Response) {
	defer func() {
		if recover() != nil {
			response = protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
		}
	}()

	response = handler(req)
	if response == nil {
		return protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
	}
	return response
}

func allowMethods(methods map[string]Handler) []string {
	allowed := make([]string, 0, len(methods)+1)
	for method := range methods {
		allowed = append(allowed, method)
	}
	if _, hasGET := methods["GET"]; hasGET {
		if _, hasHEAD := methods["HEAD"]; !hasHEAD {
			allowed = append(allowed, "HEAD")
		}
	}
	sort.Strings(allowed)
	return allowed
}
