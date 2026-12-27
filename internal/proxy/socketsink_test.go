package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// fixedDropSink is a sink that reports a preset drop count, for exercising the
// optional DropCounter interface.
type fixedDropSink struct{ n uint64 }

func (fixedDropSink) Emit(Envelope)     {}
func (fixedDropSink) Close() error      { return nil }
func (s fixedDropSink) Dropped() uint64 { return s.n }

func TestMultiSinkTotalsDropsAcrossCountingSinks(t *testing.T) {
	// NopSink does not implement DropCounter, so it is skipped rather than failing.
	m := NewMultiSink(fixedDropSink{3}, NopSink(), fixedDropSink{4})
	if got := m.Dropped(); got != 7 {
		t.Fatalf("MultiSink.Dropped() = %d, want 7 (3 + 4)", got)
	}
}

// TestSocketSinkEmitAfterCloseDoesNotPanic guards the shutdown race where a proxy
// goroutine still emits after Close. The channel must stay open, so a late emit
// drops into the default case instead of panicking on a send to a closed channel.
func TestSocketSinkEmitAfterCloseDoesNotPanic(t *testing.T) {
	s := NewSocketSink(filepath.Join(t.TempDir(), "no-such.sock"), 1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// More emits than the buffer holds, so at least one exercises the drop path.
	for range 5 {
		s.Emit(Envelope{SessionID: "s", Seq: 1})
	}
	if s.Dropped() == 0 {
		t.Fatal("post-close emits beyond the buffer should be counted as dropped")
	}
}

// TestSocketSinkCloseReturnsWhenTheHubStopsReading. The live view is best
// effort, and a hub that connects and then stops reading, a TUI suspended with
// Ctrl-Z say, only ever cost frames, which Emit drops once the buffer is full.
// It also held the shim up. The pump sat inside a write with no deadline, Close
// waited for the pump, and the shim waited on Close before it could exit after
// its server did.
func TestSocketSinkCloseReturnsWhenTheHubStopsReading(t *testing.T) {
	// Under /tmp for the same reason as sink_markup_test.go: a socket path is
	// limited to 104 bytes on macOS, which a TempDir of this test's name exceeds.
	dir, err := os.MkdirTemp("/tmp", "mcpsnoop")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	addr := filepath.Join(dir, "stalled.sock")
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()
	s := NewSocketSink(addr, 16)
	hub := <-accepted
	defer hub.Close()

	// A small receive buffer and a frame far larger than any socket buffer, so
	// the pump is inside its write for as long as the hub leaves the bytes there.
	if err := hub.(*net.UnixConn).SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	s.Emit(Envelope{SessionID: "s", Seq: 1, Text: string(bytes.Repeat([]byte("x"), 1<<20))})
	// The hub seeing bytes is what says the write has begun.
	if err := hub.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Read(make([]byte, 16)); err != nil {
		t.Fatalf("the frame never started arriving: %v", err)
	}

	closed := make(chan struct{})
	go func() {
		_ = s.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return while the hub was connected and not reading")
	}
}

// TestSocketSinkCountsALateEmit. The channel stays open so that a late emit
// cannot panic, and nobody reads it after Close, so an envelope that lands
// there is as lost as one a full buffer turned away. It used to be counted as
// neither.
func TestSocketSinkCountsALateEmit(t *testing.T) {
	s := NewSocketSink(filepath.Join(t.TempDir(), "no-such.sock"), 8)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		s.Emit(Envelope{SessionID: "s", Seq: uint64(i)})
	}
	if got := s.Dropped(); got != 5 {
		t.Fatalf("Dropped() = %d, want the 5 envelopes emitted after Close", got)
	}
	if got := len(s.ch); got != 0 {
		t.Fatalf("%d late envelope(s) were queued into a channel nobody reads", got)
	}
}

// TestSocketSinkPumpThatStartsAfterCloseWritesNothing. Close and the pump
// publish a connection under one lock, but the dial comes before both. A dial
// that succeeded just before Close found no connection to fail, and the pump
// for it started after. With an envelope queued and ctx already done, the
// pump's select took either case, and on the envelope it sat in a write to a
// hub that was not reading. Close waits for the pump, so the shim hung again.
//
// The interleaving is made rather than raced: Close has returned before the
// pump starts. Without the check the pump picks the queued envelope half the
// time, so the case is repeated until it would have.
func TestSocketSinkPumpThatStartsAfterCloseWritesNothing(t *testing.T) {
	// Under /tmp for the same reason as sink_markup_test.go: a socket path is
	// limited to 104 bytes on macOS, which a TempDir of this test's name exceeds.
	dir, err := os.MkdirTemp("/tmp", "mcpsnoop")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	for range 16 {
		s := NewSocketSink(filepath.Join(dir, "no-such.sock"), 1)
		s.Emit(Envelope{SessionID: "s", Seq: 1})
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		// The connection of a dial that succeeded before Close, which Close
		// never saw, on a pipe nobody reads from.
		a, b := net.Pipe()
		conn := &noticingConn{Conn: a}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			s.pump(ctx, conn)
		}()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			_ = b.Close()
			<-returned
			t.Fatal("the pump sat in a write on a connection Close never saw")
		}
		if conn.written.Load() {
			t.Fatal("the pump began a write on a connection Close never saw")
		}
		// The connection is closed rather than left open, so the hub sees it end.
		_ = b.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := b.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("a read on the hub's end = %v, want EOF from a closed connection", err)
		}
		_ = b.Close()
	}
}

// noticingConn is a connection that remembers whether anything was written.
type noticingConn struct {
	net.Conn
	written atomic.Bool
}

func (c *noticingConn) Write(p []byte) (int, error) {
	c.written.Store(true)
	return c.Conn.Write(p)
}
