package server

import "sync/atomic"

// Stats is a point-in-time snapshot of server connection and error counters.
type Stats struct {
	ActiveConnections   int64
	PeakConnections     int64
	AcceptedConnections int64
	RejectedConnections int64
	RequestsServed      int64
	IdleTimeouts        int64
	ReadTimeouts        int64
	WriteTimeouts       int64
	ParseErrors         int64
	PeerErrors          int64
}

type counters struct {
	active     atomic.Int64
	peak       atomic.Int64
	accepted   atomic.Int64
	rejected   atomic.Int64
	requests   atomic.Int64
	idleTO     atomic.Int64
	readTO     atomic.Int64
	writeTO    atomic.Int64
	parseErrs  atomic.Int64
	peerErrors atomic.Int64
}

// updatePeak raises peak to active when active is larger.
func (c *counters) updatePeak(active int64) {
	for {
		peak := c.peak.Load()
		if active <= peak || c.peak.CompareAndSwap(peak, active) {
			return
		}
	}
}

// Stats returns a consistent-enough snapshot of the server counters.
func (s *Server) Stats() Stats {
	c := &s.stats
	return Stats{
		ActiveConnections:   c.active.Load(),
		PeakConnections:     c.peak.Load(),
		AcceptedConnections: c.accepted.Load(),
		RejectedConnections: c.rejected.Load(),
		RequestsServed:      c.requests.Load(),
		IdleTimeouts:        c.idleTO.Load(),
		ReadTimeouts:        c.readTO.Load(),
		WriteTimeouts:       c.writeTO.Load(),
		ParseErrors:         c.parseErrs.Load(),
		PeerErrors:          c.peerErrors.Load(),
	}
}
