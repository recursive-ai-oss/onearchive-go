package zstdcore

import (
	"errors"
	"math/bits"

	"recursiveai.org/go/onearchive/internal/core"
)

// gear holds the 256 constants of the rolling hash that picks the positions
// long-distance matching looks at: a SplitMix64 sequence.
var gear = func() (g [256]uint64) {
	seed := uint64(0x2545F4914F6CDD1D)
	for i := range g {
		seed += 0x9E3779B97F4A7C15
		z := (seed ^ seed>>30) * 0xBF58476D1CE4E5B9
		z = (z ^ z>>27) * 0x94D049BB133111EB
		g[i] = z ^ z>>31
	}
	return g
}()

// gearSpan is how many bytes the rolling hash covers: each shifts it by a bit.
const gearSpan = 64

// LongMatch is a long-distance match of Length bytes from Distance back,
// starting Position bytes into its block.
type LongMatch struct{ Position, Length, Distance uint32 }

// LongParameters tune a LongMatcher. In every field 0 means the default, which
// depends on the window and, when it is known, the length of the content.
type LongParameters struct {
	HashLog   int // the entries of the table, as a power of two: 6 to 26
	BucketLog int // the positions kept under one hash, as a power of two: 1 to 4; 2 by default
	MinMatch  int // the shortest match reported: 16 to 4096; 64 by default
	// RateLog enters and looks up one position in 2^RateLog, chosen by
	// content: 1 to 24.
	RateLog int
}

// LongMatcher finds long repeats anywhere in a window, far beyond what a
// MatchFinder reaches. It sees the blocks of a frame in order, each with the
// history before it, and remembers positions chosen by their content, so that
// both copies of a repeat are chosen at the same places. Its matches go to
// MatchFinder.Find, which parses around them. The zero value is ready for
// Reset.
type LongMatcher struct {
	// Window is the farthest a match may reach back: 0 means 1<<windowLog.
	// Reset reads it, and refuses a negative value or one above MaxDistance.
	Window int

	table              []uint64 // buckets of check<<32 | position+1, the newest first
	hashLog, bucketLog uint
	rateLog            uint
	minMatch           int
	maxDist            int
	floor              int // where the content starts in the window: a dictionary is before it
	hash               uint64
}

// Reset makes l ready for a frame whose window log, 10 to 31, is windowLog and
// whose content is size bytes, -1 if unknown. It returns an error, and leaves l
// finding nothing, for a parameter or Window out of its range.
func (l *LongMatcher) Reset(p LongParameters, windowLog int, size int64) error {
	for _, f := range []struct{ v, least, most int }{
		{p.HashLog, 6, 26}, {p.BucketLog, 1, 4}, {p.MinMatch, 16, 4096}, {p.RateLog, 1, 24},
	} {
		if f.v != 0 && (f.v < f.least || f.v > f.most) || windowLog < MinWindowLog || windowLog > MaxWindowLog {
			l.table = l.table[:0]
			return core.Invalid(errors.New("zstdcore: a long-distance parameter out of range"))
		}
	}
	if l.Window < 0 || l.Window > MaxDistance {
		l.table = l.table[:0]
		return errWindow
	}
	log := windowLog
	if size >= 0 {
		log = min(log, bits.Len64(uint64(max(size-1, 0))))
	}
	hashLog := p.HashLog
	if hashLog == 0 {
		hashLog = min(max(log-7, 6), 24)
	}
	rate := p.RateLog
	if rate == 0 {
		rate = min(max(log-hashLog, 1), 24)
	}
	bucket := p.BucketLog
	if bucket == 0 {
		bucket = 2
	}
	l.minMatch = p.MinMatch
	if l.minMatch == 0 {
		l.minMatch = 64
	}
	l.hashLog, l.bucketLog, l.rateLog = uint(hashLog), uint(min(bucket, hashLog)), uint(rate)
	window := l.Window
	if window == 0 {
		window = 1 << windowLog
	}
	l.maxDist, l.floor, l.hash = min(window, MaxDistance), 0, 0
	if n := 1 << hashLog; cap(l.table) < n {
		l.table = make([]uint64, n)
	} else {
		l.table = l.table[:n]
		clear(l.table)
	}
	return nil
}

// Skip leaves the positions before pos, a dictionary's content, out: they will
// not be entered or matched.
func (l *LongMatcher) Skip(pos int) { l.floor = max(l.floor, pos) }

// MinMatch is the shortest match l reports, as Reset settled it.
func (l *LongMatcher) MinMatch() int { return l.minMatch }

// Size returns the bytes of the table l holds on to.
func (l *LongMatcher) Size() int { return 8 * cap(l.table) }

// Slide tells l that the first n bytes of the window have been dropped, so that
// position n is now position 0. A negative n does nothing.
func (l *LongMatcher) Slide(delta int) {
	if delta <= 0 {
		return
	}
	d := uint64(delta)
	for i, e := range l.table {
		if e&0xffffffff <= d {
			l.table[i] = 0
		} else {
			l.table[i] = e - d
		}
	}
	l.floor = max(l.floor-delta, 0)
}

// Find appends to dst the long matches of the block window[start:], in order
// and without overlap, with positions relative to start, and remembers the
// block's positions. Give it every block of the frame, in order, with the same
// history in front as MatchFinder.Find has. It finds nothing before Reset, or
// for a start outside the window.
func (l *LongMatcher) Find(dst []LongMatch, window []byte, start int) []LongMatch {
	if len(l.table) == 0 || start < 0 || start > len(window) || uint64(len(window)) > maxWindowLength {
		return dst
	}
	return l.find(window, start, dst)
}

func (l *LongMatcher) find(win []byte, start int, out []LongMatch) []LongMatch {
	end := len(win)
	hash := l.hash
	shift := (64 - l.rateLog) & 63
	index := 64 - (l.hashLog - l.bucketLog)
	done := start // where the last match ended
	for j := start; j < end; j++ {
		hash = hash<<1 + gear[win[j]]
		if hash>>shift != 0 {
			continue
		}
		i := j - (gearSpan - 1)
		if i < l.floor {
			continue
		}
		mixed := (hash ^ hash>>29) * 0xBF58476D1CE4E5B9
		at := int(mixed>>index) << l.bucketLog
		bucket := l.table[at : at+1<<l.bucketLog]
		check := mixed & 0xffffffff
		if i >= done {
			var from, n, off int
			for _, e := range bucket {
				c := int(e&0xffffffff) - 1
				if c < 0 || e>>32 != check || i-c > l.maxDist || c >= i {
					continue
				}
				fwd := matchLen(win, c, i, end)
				if fwd == 0 {
					continue
				}
				back := 0
				for i-back > done && c-back > l.floor && win[i-back-1] == win[c-back-1] {
					back++
				}
				if fwd+back > n {
					from, n, off = i-back, fwd+back, i-c
				}
			}
			if n >= l.minMatch {
				out = append(out, LongMatch{uint32(from - start), uint32(n), uint32(off)})
				done = from + n
			}
		}
		copy(bucket[1:], bucket)
		bucket[0] = check<<32 | uint64(i+1)
	}
	l.hash = hash
	return out
}
