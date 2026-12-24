package core

import (
	"errors"
	"sync/atomic"
)

var errConcurrentRead = errors.New("onearchive: another call of the same reader is still reading")

const (
	guardBusy   = 1 << iota // a read, or the release, is running
	guardClosed             // Close has been called
)

// Guard keeps what a reader has borrowed from being given back while the reader
// is using it: a Close that arrives during a read leaves the release to that
// read, and does not wait for it. The zero Guard is open and idle.
type Guard struct{ state atomic.Uint32 }

// Enter starts a read. It returns closed after Close, and an error of its own
// while another read is running. After nil the caller calls Leave.
func (g *Guard) Enter(closed error) error {
	if g.state.CompareAndSwap(0, guardBusy) {
		return nil
	}
	if g.Closed() {
		return closed
	}
	return errConcurrentRead
}

// Leave ends a read. If it returns true, Close was called meanwhile: the caller
// releases the reader and then calls Released.
func (g *Guard) Leave() (release bool) { return !g.state.CompareAndSwap(guardBusy, 0) }

// Close marks the reader closed. If it returns true, no read is running: the
// caller releases the reader and then calls Released.
func (g *Guard) Close() (release bool) {
	for {
		s := g.state.Load()
		if g.state.CompareAndSwap(s, s|guardBusy|guardClosed) {
			return s&guardBusy == 0
		}
	}
}

// Released ends a release.
func (g *Guard) Released() { g.state.Store(guardClosed) }

// Closed reports whether Close has been called.
func (g *Guard) Closed() bool { return g.state.Load()&guardClosed != 0 }

// Reopen undoes Close. It reports whether nothing is running, so that the
// caller may give back what the reader holds.
func (g *Guard) Reopen() (idle bool) {
	for {
		s := g.state.Load()
		// A reader that is not closed, the usual case, costs a load.
		if s&guardClosed == 0 || g.state.CompareAndSwap(s, s&^guardClosed) {
			return s&guardBusy == 0
		}
	}
}
