package server

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/sumit-kamble/meka/internal/parser"
	"github.com/sumit-kamble/meka/internal/protocol"
)

const readBufferSize = 4 << 10

var readerPool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, readBufferSize)
	},
}

func getReader(r io.Reader) *bufio.Reader {
	br := readerPool.Get().(*bufio.Reader)
	br.Reset(r)
	return br
}

func putReader(br *bufio.Reader) {
	br.Reset(nil)
	readerPool.Put(br)
}

// serveConn runs the connection lifecycle for one admitted connection:
// wait for a request under IdleTimeout, activate it, read the request under
// ReadTimeout, run the handler, write the response under WriteTimeout, then
// either return to idle for keep-alive or close.
func (s *Server) serveConn(c *conn) {
	reader := getReader(c.nc)
	defer func() {
		putReader(reader)
		_ = c.nc.Close()
		s.removeConn(c)
		s.wg.Done()
	}()

	for {
		if err := c.nc.SetReadDeadline(time.Now().Add(s.cfg.IdleTimeout)); err != nil {
			s.recordPeerError(err)
			return
		}
		if _, err := reader.Peek(1); err != nil {
			s.handleIdleWaitError(err)
			return
		}

		if !s.activate(c) {
			return
		}

		if err := c.nc.SetReadDeadline(time.Now().Add(s.cfg.ReadTimeout)); err != nil {
			s.recordPeerError(err)
			return
		}

		req, err := parser.ReadRequest(reader, s.cfg.Limits)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			var parseErr *parser.Error
			if errors.As(err, &parseErr) {
				s.stats.parseErrs.Add(1)
				_ = s.writeError(c.nc, parseErr.Status)
				return
			}
			if isTimeout(err) {
				s.stats.readTO.Add(1)
				return
			}
			s.recordPeerError(err)
			return
		}

		response := s.serveRequest(req)
		keepAlive := req.KeepAlive() && !s.isDraining()
		if strings.EqualFold(response.Headers.Get("Connection"), "close") {
			keepAlive = false
		}

		if err := s.writeResponse(c.nc, response, keepAlive, req.Method == "HEAD"); err != nil {
			return
		}
		s.stats.requests.Add(1)

		if !keepAlive {
			return
		}
		if !s.deactivate(c) {
			return
		}
	}
}

func (s *Server) serveRequest(req *parser.Request) (response *protocol.Response) {
	defer func() {
		if recover() != nil {
			response = protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
		}
	}()
	response = s.handler.Serve(req)
	if response == nil {
		return protocol.Text(protocol.StatusInternalServerError, "Internal Server Error\n")
	}
	return response
}

func (s *Server) handleIdleWaitError(err error) {
	if isTimeout(err) {
		if !s.isDraining() {
			s.stats.idleTO.Add(1)
		}
		return
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return
	}
	s.recordPeerError(err)
}

func (s *Server) writeResponse(nc net.Conn, response *protocol.Response, keepAlive, suppressBody bool) error {
	if err := nc.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout)); err != nil {
		s.recordPeerError(err)
		return err
	}
	options := protocol.WriteOptions{KeepAlive: keepAlive, SuppressBody: suppressBody}
	if err := protocol.WriteResponse(nc, response, options); err != nil {
		if isTimeout(err) {
			s.stats.writeTO.Add(1)
		} else if !(errors.Is(err, net.ErrClosed) && s.isDraining()) {
			s.stats.peerErrors.Add(1)
		}
		return err
	}
	return nil
}

func (s *Server) writeError(nc net.Conn, status int) error {
	response := protocol.Text(status, protocol.StatusText(status)+"\n")
	return s.writeResponse(nc, response, false, false)
}

func (s *Server) recordPeerError(err error) {
	if errors.Is(err, net.ErrClosed) && s.isDraining() {
		return
	}
	s.stats.peerErrors.Add(1)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
