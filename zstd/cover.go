package zstd

import (
	"cmp"
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
)

// noDmer marks a position where no substring is counted.
const noDmer = math.MaxUint32

// dmers is what counting the substrings of one length finds in the samples.
type dmers struct {
	ids   []uint32   // the id of the substring at each position of the data
	total []uint32   // the number of samples that hold each id
	held  [][]uint32 // the same among the samples of each group that is held out
}

// dmerKey returns a number that stands for the d bytes at the start of b.
func dmerKey(b []byte, d int) uint64 {
	var w [16]byte
	copy(w[:], b[:d])
	a := binary.LittleEndian.Uint64(w[:])
	if d <= 8 {
		return a
	}
	last := binary.LittleEndian.Uint64(b[d-8:])
	return a*0xC2B2AE3D27D4EB4F ^ bits.RotateLeft64(last*0x165667B19E3779F9, 31)
}

// count counts the substrings of d bytes: in how many samples each occurs.
// t.mu is held.
func (t *trainer) count(d int) *dmers {
	if c := t.counts[d]; c != nil {
		return c
	}
	c := &dmers{ids: make([]uint32, len(t.data))}
	for i := range c.ids {
		c.ids[i] = noDmer
	}
	var seen map[uint64]uint32
	var shift uint
	step := 1
	n := 0
	if t.cfg.algorithm == Cover {
		seen = map[uint64]uint32{}
	} else {
		b := min(max(bits.Len(uint(len(t.data)))+2, 12), t.cfg.hashBits)
		shift, step, n = uint(64-b), t.cfg.accel, 1<<b
	}
	from := 0
	for i, end := range t.ends {
		for p := from; p+d <= end; p += step {
			key := dmerKey(t.data[p:end], d)
			if seen == nil {
				c.ids[p] = uint32((key * 0x9E3779B97F4A7C15) >> (shift & 63))
				continue
			}
			id, ok := seen[key]
			if !ok {
				id = uint32(len(seen))
				seen[key] = id
			}
			c.ids[p] = id
		}
		from = t.ends[i]
	}
	if seen != nil {
		n = len(seen)
	}
	c.total = make([]uint32, n)
	if t.groups > 1 {
		c.held = make([][]uint32, min(t.groups, 4))
		for i := range c.held {
			c.held[i] = make([]uint32, n)
		}
	}
	last := make([]uint32, n) // the sample that counted each id last, plus one
	from = 0
	for i, end := range t.ends {
		for _, id := range c.ids[from:end] {
			if id != noDmer && last[id] != uint32(i+1) {
				last[id] = uint32(i + 1)
				c.total[id]++
				if g := t.group[i]; g < len(c.held) {
					c.held[g][id]++
				}
			}
		}
		from = end
	}
	t.counts[d] = c
	return c
}

// fold is the samples trained on when one group is held out, end to end.
type fold struct {
	data []byte
	ids  []uint32
	freq []uint32 // the number of those samples that hold each id
}

// fold returns the fold that holds out group f, or all the samples if f is -1
// or there is only one group.
func (t *trainer) fold(d, f int) *fold {
	if t.groups == 1 {
		f = -1
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.folds[[2]int{d, f}]; s != nil {
		return s
	}
	c := t.count(d)
	s := &fold{data: t.data, ids: c.ids, freq: c.total}
	if f >= 0 {
		s.data, s.ids = nil, nil
		from := 0
		for i, end := range t.ends {
			if t.group[i] != f {
				s.data = append(s.data, t.data[from:end]...)
				s.ids = append(s.ids, c.ids[from:end]...)
			}
			from = end
		}
		s.freq = slices.Clone(c.total)
		for id, n := range c.held[f] {
			s.freq[id] -= n
		}
	}
	t.folds[[2]int{d, f}] = s
	return s
}

// isqrt returns the floor of the square root of v.
func isqrt(v uint32) uint32 {
	var r uint32
	for bit := uint32(1) << 15; bit != 0; bit >>= 1 {
		if t := r | bit; uint64(t)*uint64(t) <= uint64(v) {
			r = t
		}
	}
	return r
}

// choose selects at most budget bytes of content by COVER: the fold is cut into
// as many epochs as segments fit the budget, each gives the segment whose
// substrings are worth most, and what a chosen segment holds is worth nothing
// after that.
func (s *fold) choose(p CoverParameters, budget int) []byte {
	weight := make([]uint16, len(s.freq))
	for id, n := range s.freq {
		if n < 2 {
			continue // in one sample only: it cannot help another
		}
		n = min(n, math.MaxUint16)
		if p.Score == ScoreSquareRoot {
			n = isqrt(n << 16)
		}
		weight[id] = uint16(n)
	}
	active := make([]uint32, len(s.freq)) // the occurrences of each id in the window
	type segment struct {
		score       uint64
		from, epoch int
		n           int
	}
	var chosen []segment
	k, d, size := p.SegmentSize, p.DmerSize, len(s.data)
	epochs := min(max((budget+k-1)/k, 1), max(1, size/k))
	room := budget
	for e := range epochs {
		lo, hi := e*(size/epochs), (e+1)*(size/epochs)
		if e == epochs-1 {
			hi = size
		}
		w := min(k, room, hi-lo)
		if w < d {
			continue
		}
		span := w - d + 1 // the positions whose substrings fit a window
		var score, best uint64
		at := lo
		add := func(i int) {
			if id := s.ids[i]; id != noDmer {
				if active[id] == 0 {
					score += uint64(weight[id])
				}
				active[id]++
			}
		}
		remove := func(i int) {
			if id := s.ids[i]; id != noDmer {
				if active[id]--; active[id] == 0 {
					score -= uint64(weight[id])
				}
			}
		}
		for i := lo; i < lo+span; i++ {
			add(i)
		}
		for from := lo; ; from++ {
			if score > best {
				best, at = score, from
			}
			if from+w >= hi {
				for i := from; i < from+span; i++ {
					remove(i)
				}
				break
			}
			add(from + span)
			remove(from)
		}
		if best == 0 {
			continue
		}
		chosen = append(chosen, segment{best, at, e, w})
		for _, id := range s.ids[at : at+span] {
			if id != noDmer {
				weight[id] = 0
			}
		}
		room -= w
	}
	// The most useful content goes last, nearest what it serves.
	slices.SortFunc(chosen, func(a, b segment) int {
		return cmp.Or(cmp.Compare(a.score, b.score), cmp.Compare(a.epoch, b.epoch))
	})
	var out []byte
	for _, c := range chosen {
		out = append(out, s.data[c.from:c.from+c.n]...)
	}
	if len(out) == 0 {
		out = slices.Clone(s.data[:min(budget, size)])
	}
	// Repeat offsets need some content to point into.
	if len(out) < minRawContent {
		out = append(slices.Clone(s.data[:minRawContent-len(out)]), out...)
	}
	return out
}
