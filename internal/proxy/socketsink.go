package proxy

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/jsonwire"
)

// MultiSink fans an envelope out to several sinks. The shim uses it to write the
// durable JSONL file AND stream to the hub at the same time.
type MultiSink struct {
	sinks []Sink
}

// NewMultiSink returns a Sink that forwards to all of sinks.
func NewMultiSink(sinks ...Sink) *MultiSink { return &MultiSink{sinks: sinks} }

func (m *MultiSink) Emit(e Envelope) {
	for _, s := range m.sinks {
		s.Emit(e)
	}
}

func (m *MultiSink) Close() error {
	var first error
	for _, s := range m.sinks {
		if err := s.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Dropped totals the drops of every child sink that counts them, so a caller can
// report data loss without every sink implementing the optional interface.
func (m *MultiSink) Dropped() uint64 {
	var total uint64
	for _, s := range m.sinks {
		if d, ok := s.(DropCounter); ok {
			total += d.Dropped()
		}
	}
	return total
}

// SocketSink streams envelopes to the hub over a unix socket. It is best-effort
// by design. If the hub isn't running yet it keeps retrying in the background
// (the client spawns the shim whenever it likes, the user opens the TUI whenever
// they like, neither must start first), and it drops frames rather than ever
// blocking the proxied stream. Durability is the file sink's job. This one only
// powers the live view.
type SocketSink struct {
	addr    string
	ch      chan Envelope
	cancel  context.CancelFunc
	done    chan struct{}
	once    sync.Once
	dropped atomic.Uint64

	// mu pairs Emit with Close, the way AsyncSink's does, and guards conn. conn
	// is the connection the pump is writing to, nil while none is.
	mu     sync.RWMutex
	closed bool
	conn   net.Conn
}

// NewSocketSink dials addr (a unix socket path) lazily and keeps it connected.
func NewSocketSink(addr string, buffer int) *SocketSink {
	if buffer <= 0 {
		buffer = 4096
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &SocketSink{
		addr:   addr,
		ch:     make(chan Envelope, buffer),
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go s.run(ctx)
	return s
}

func (s *SocketSink) run(ctx context.Context) {
	defer close(s.done)
	const minBackoff, maxBackoff = 200 * time.Millisecond, 2 * time.Second
	backoff := minBackoff
	var d net.Dialer
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := d.DialContext(ctx, "unix", s.addr)
		if err != nil {
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = minBackoff
		s.pump(ctx, conn)
	}
}

// pump encodes envelopes to conn until a write fails or ctx is cancelled.
//
// The connection is published under the lock Close takes, and only if Close has
// not already been through. A dial that succeeded just before Close found no
// connection to fail, and a pump that then published its own would be past the
// check: with an envelope queued and ctx already done, its select takes either
// case, and on the envelope it sat in a write to a hub that was not reading.
// Close waits for the pump, so that was the hang again. A pump that arrives
// late closes its connection and writes nothing.
func (s *SocketSink) pump(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.conn = conn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.conn == conn {
			s.conn = nil
		}
		s.mu.Unlock()
	}()
	enc := jsonwire.NewEncoder(conn)
	for {
		select {
		case <-ctx.Done():
			return
		case env := <-s.ch:
			if err := enc.Encode(env); err != nil {
				return // hub went away, outer loop will redial
			}
		}
	}
}

// Emit queues env, dropping it if the sink is closed or the buffer is full. The
// lock is what makes the count exact: once Close has set closed, with the write
// lock held, no send is in flight and none starts, so a late envelope is counted
// instead of left in a channel nobody will read.
func (s *SocketSink) Emit(env Envelope) {
	if !s.mu.TryRLock() {
		s.dropped.Add(1)
		return
	}
	defer s.mu.RUnlock()
	if s.closed {
		s.dropped.Add(1)
		return
	}
	select {
	case s.ch <- env:
	default:
		s.dropped.Add(1)
	}
}

// Dropped reports how many envelopes were dropped (buffer full or hub absent).
func (s *SocketSink) Dropped() uint64 { return s.dropped.Load() }

func (s *SocketSink) Close() error {
	// Cancel to stop run/pump, but deliberately do not close s.ch. A proxy
	// goroutine can still emit during shutdown (e.g. an SSE tap draining after the
	// HTTP server's grace period), and a send on a closed channel panics even
	// under select. With the channel open, that late emit drops into Emit's
	// closed branch instead.
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.cancel()
		// The pump checks ctx between envelopes only, and a write has no deadline,
		// so a hub that is connected and not reading, a TUI suspended with Ctrl-Z
		// say, parks the pump inside Write. Close waits for the pump, so the shim,
		// which waits on Close before it exits, stayed up for as long as the hub
		// did. Closing the connection fails that write at once.
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.mu.Unlock()
	})
	<-s.done
	return nil
}

// sleep waits for d or until ctx is cancelled. Returns false if cancelled.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
