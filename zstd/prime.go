package zstd

import "slices"

// primed is what a matcher holds after entering a dictionary's content, kept so
// that the next frame copies it instead of doing the work again.
type primed struct {
	p           params
	reach       int
	hash, chain []uint32
	next        int
}

// maxPrimed bounds the parameter sets a dictionary keeps tables for.
const maxPrimed = 4

// prime enters the dictionary content, which the window starts with, into the
// matcher of a frame.
func (e *encoder) prime(content []byte) {
	m, d := &e.match, e.cfg.dict
	reach := min(m.maxDist, len(content))
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.primed {
		if s.p == m.p && s.reach == reach {
			copy(m.hash, s.hash)
			copy(m.chain, s.chain)
			m.next = s.next
			return
		}
	}
	m.primeFrom(content, 0, len(content))
	s := &primed{m.p, reach, slices.Clone(m.hash), slices.Clone(m.chain), m.next}
	if len(d.primed) == maxPrimed {
		d.primed = slices.Delete(d.primed, 0, 1)
	}
	d.primed = append(d.primed, s)
}
