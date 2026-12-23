package zstd

import (
	"math/bits"
	"slices"

	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// primed is what a matcher holds after entering a dictionary's content, kept so
// that the next frame copies it instead of doing the work again.
type primed struct {
	p     zstdcore.Parameters
	reach int
	far   int // the bits of the maxDist the tables were made for
	match zstdcore.MatchFinder
}

// maxPrimed bounds the parameter sets a dictionary keeps tables for.
const maxPrimed = 4

// prime enters the dictionary content, which the window starts with, into the
// matcher of a frame.
func (e *encoder) prime(content []byte) {
	m, d := &e.match, e.cfg.dict
	reach := min(e.maxDist, maxDistance, len(content))
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.primed {
		if s.p == e.p && s.reach == reach && s.far == bits.Len(uint(e.maxDist)) {
			m.CopyFrom(&s.match)
			return
		}
	}
	// The content is within the window the finder was made for.
	_ = m.Insert(content, 0, len(content))
	s := &primed{p: e.p, reach: reach, far: bits.Len(uint(e.maxDist))}
	s.match.CopyFrom(m)
	if len(d.primed) == maxPrimed {
		d.primed = slices.Delete(d.primed, 0, 1)
	}
	d.primed = append(d.primed, s)
}
