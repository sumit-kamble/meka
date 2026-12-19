package main

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
	"github.com/sumit-kamble/meka/internal/router"
	"github.com/sumit-kamble/meka/internal/server"
)

const (
	listenAddress   = ":8080"
	shutdownTimeout = 10 * time.Second
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(server.DefaultConfig(), newRouter())

	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		log.Fatalf("listen on %s: %v", listenAddress, err)
	}

	log.Printf("listening on http://localhost%s", listenAddress)

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, server.ErrServerClosed) {
			log.Fatalf("serve: %v", err)
		}
	case <-ctx.Done():
		stop()
		log.Printf("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
			_ = srv.Close()
		}
		cancel()
		if err := <-serveErr; err != nil && !errors.Is(err, server.ErrServerClosed) {
			log.Printf("serve: %v", err)
		}
		log.Printf("shutdown complete")
	}
}

func newRouter() *router.Router {
	rt := router.New()
	rt.Handle("GET", "/hello", handleHello)
	rt.Handle("DELETE", "/hello", handleDeleteHello)
	rt.Handle("GET", "/greet", handleGreet)
	rt.Handle("POST", "/echo", handleEcho)
	rt.Handle("PUT", "/echo", handleEcho)
	return rt
}

func handleHello(*parser.Request) *protocol.Response {
	return protocol.Text(protocol.StatusOK, "Hello World")
}

func handleGreet(req *parser.Request) *protocol.Response {
	name := req.Query.Get("name")
	if name == "" {
		name = "World"
	}
	return protocol.Text(protocol.StatusOK, "Hello, "+name+"!")
}

func handleEcho(req *parser.Request) *protocol.Response {
	contentType := req.Header("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	response := protocol.NewResponse(protocol.StatusOK, req.Body)
	response.SetHeader("Content-Type", contentType)
	return response
}

func handleDeleteHello(*parser.Request) *protocol.Response {
	return protocol.NewResponse(protocol.StatusNoContent, nil)
}
