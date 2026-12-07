package main

import (
	"bufio"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
	"github.com/sumit-kamble/meka/internal/router"
)

const (
	listenAddress = ":8080"
	readTimeout   = 10 * time.Second
	writeTimeout  = 10 * time.Second
)

var limits = parser.DefaultLimits()

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	rt := newRouter()

	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		log.Fatalf("listen on %s: %v", listenAddress, err)
	}
	defer listener.Close()

	log.Printf("listening on http://localhost%s", listenAddress)

	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Fatalf("accept connection: %v", err)
		}

		go handleConn(conn, rt)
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

func handleConn(conn net.Conn, rt *router.Router) {
	defer conn.Close()

	remote := conn.RemoteAddr().String()
	log.Printf("%s connected", remote)

	reader := bufio.NewReaderSize(conn, 4<<10)

	for {
		if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
			log.Printf("%s set read deadline: %v", remote, err)
			return
		}

		req, err := parser.ReadRequest(reader, limits)
		if err != nil {
			if errors.Is(err, io.EOF) {
				log.Printf("%s disconnected", remote)
				return
			}

			var parseErr *parser.Error
			if errors.As(err, &parseErr) {
				log.Printf("%s request rejected: %v", remote, err)
				writeError(conn, remote, parseErr.Status)
			} else {
				log.Printf("%s read request: %v", remote, err)
			}
			return
		}

		response := rt.Serve(req)
		keepAlive := req.KeepAlive()
		if strings.EqualFold(response.Headers.Get("Connection"), "close") {
			keepAlive = false
		}

		if err := writeResponse(conn, remote, response, keepAlive, req.Method == "HEAD"); err != nil {
			return
		}
		if !keepAlive {
			return
		}
	}
}

func writeError(conn net.Conn, remote string, status int) {
	response := protocol.Text(status, protocol.StatusText(status)+"\n")
	_ = writeResponse(conn, remote, response, false, false)
}

func writeResponse(conn net.Conn, remote string, response *protocol.Response, keepAlive, suppressBody bool) error {
	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		log.Printf("%s set write deadline: %v", remote, err)
		return err
	}

	options := protocol.WriteOptions{KeepAlive: keepAlive, SuppressBody: suppressBody}
	if err := protocol.WriteResponse(conn, response, options); err != nil {
		log.Printf("%s write response: %v", remote, err)
		return err
	}

	log.Printf("%s responded %d %s (%d body bytes)", remote, response.StatusCode, protocol.StatusText(response.StatusCode), len(response.Body))
	return nil
}
