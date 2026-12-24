package ppmd

import (
	"sync"
	"weak"
)

// Model memory is large and a stream often uses little of it, so allocating or
// clearing all of it for each stream would cost far more than decoding does.
// Blocks are therefore shared by everything in the package, and only what a
// stream wrote is cleared when its model gives a block back.

// arena is a block of model memory. All of b is zero while no model holds it.
type arena struct{ b []byte }

var arenas struct {
	sync.Mutex
	free []weak.Pointer[arena]
	// keep holds the free arenas strongly until the garbage collector empties
	// it, so that idle memory is given up. It is only ever put into: an arena
	// is found through free, on whichever processor the caller runs.
	keep sync.Pool
}

// getArena returns a free arena of at least n bytes, the smallest there is, or
// a new one.
func getArena(n int) *arena {
	arenas.Lock()
	defer arenas.Unlock()
	var best *arena
	at, largest := 0, 0
	free := arenas.free[:0]
	for _, w := range arenas.free {
		a := w.Value()
		if a == nil {
			continue
		}
		if len(a.b) >= n && (best == nil || len(a.b) < len(best.b)) {
			best, at = a, len(free)
		}
		largest = max(largest, len(a.b))
		free = append(free, w)
	}
	clear(arenas.free[len(free):])
	if best != nil {
		free = append(free[:at], free[at+1:]...)
	}
	arenas.free = free
	if best != nil {
		return best
	}
	// Streams that ask for a little more each time must not get a new block
	// each time: a block that has to replace a smaller one is at least twice
	// its size, up to the default limit.
	return &arena{b: make([]byte, max(n, min(2*largest, DefaultMaxMemory+4)))}
}

func putArena(a *arena) {
	arenas.Lock()
	defer arenas.Unlock()
	arenas.free = append(arenas.free, weak.Make(a))
	arenas.keep.Put(a)
}

// region is the arena a model works in and how far the model has written into
// it: below textHi, from unitsLo to loHi and from hiLo to the end.
type region struct {
	a                           *arena
	textHi, unitsLo, loHi, hiLo uint32
}

// acquire returns a cleared block for a model of size bytes. The first bytes
// are padding, so that the units, which end with the block, start on a
// multiple of four.
func (r *region) acquire(size uint32) block {
	n := int(size) + int(-size&3)
	*r = region{a: getArena(n), unitsLo: uint32(n), hiLo: uint32(n)}
	return block(r.a.b[:n:n])
}

// note records how far the two ends of the unit area have come, before the
// model moves them back.
func (r *region) note(loUnit, hiUnit uint32) {
	r.loHi, r.hiLo = max(r.loHi, loUnit), min(r.hiLo, hiUnit)
}

// giveBack clears what was written to m and gives the block back.
func (r *region) giveBack(m block, loUnit, hiUnit uint32) {
	if r.a == nil {
		return
	}
	r.note(loUnit, hiUnit)
	clear(m[:r.textHi])
	// Joining free blocks marks the unit after the low end as in use.
	if end := min(len(m), int(r.loHi)+unitSize); int(r.unitsLo) < end {
		clear(m[r.unitsLo:end])
	}
	clear(m[r.hiLo:])
	putArena(r.a)
	r.a = nil
}
