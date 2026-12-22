package zstd

import (
	"errors"
	"math/bits"
	"strconv"
)

// LongDistance tunes long-distance matching (see WithLongDistance). In every
// field 0 means the default, which depends on the window and, when it is known,
// the length of the content.
type LongDistance struct {
	// HashLog is the number of entries of the table of positions, as a power of
	// two from 6 to 26. Each takes 8 bytes. The default is 7 less than the
	// window log, at least 6 and at most 24.
	HashLog int
	// BucketLog is the number of positions kept under one hash, as a power of
	// two from 1 to 4. The default is 2.
	BucketLog int
	// MinMatch is the shortest long-distance match taken, from 16 to 4096
	// bytes. The default is 64.
	MinMatch int
	// RateLog sets how often a position is entered and looked up: one in
	// 2^RateLog, chosen by content, from 1 to 24. The default is the window log
	// less HashLog, at least 1.
	RateLog int
}

// defaultLongWindowLog is the window long-distance matching uses unless
// WithWindowLog gives one.
const defaultLongWindowLog = 27

// WithLongDistance adds a second matcher that finds long repeats anywhere in
// the window, far beyond what the level's own search reaches, as zstd --long
// does. The zero LongDistance takes every default.
//
// Unless WithWindowLog is given, the window becomes 128 MiB, or less for
// content known to be shorter. A frame with a window over 8 MiB needs a decoder
// told to accept it (see WithLimits). A Writer holds up to two windows of
// history. The content of a dictionary is not searched this way.
func WithLongDistance(p LongDistance) WriterOption {
	return func(c *writerConfig) {
		for _, f := range []struct {
			name        string
			v, min, max int
		}{
			{"hash log", p.HashLog, 6, 26},
			{"bucket log", p.BucketLog, 1, 4},
			{"minimum match", p.MinMatch, 16, 4096},
			{"rate log", p.RateLog, 1, 24},
		} {
			if f.v != 0 && (f.v < f.min || f.v > f.max) {
				c.invalid = errors.New("zstd: long-distance " + f.name + " must be 0 or from " +
					strconv.Itoa(f.min) + " to " + strconv.Itoa(f.max) + ", not " + strconv.Itoa(f.v))
				return
			}
		}
		c.long, c.longDistance = p, true
	}
}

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

// longMatch is a long-distance match of n bytes at distance off, starting pos
// bytes into its block.
type longMatch struct{ pos, n, off uint32 }

// longMatcher finds long repeats. It sees the blocks of a frame in order, each
// with the history before it, and remembers positions chosen by their content,
// so that both copies of a repeat are chosen at the same places.
type longMatcher struct {
	table              []uint64 // buckets of check<<32 | position+1, the newest first
	hashLog, bucketLog uint
	rateLog            uint
	minMatch           int
	maxDist            int
	floor              int // where the content starts in the window: a dictionary is before it
	hash               uint64
}

// reset prepares l for a frame whose window log is windowLog and whose content
// is size bytes, -1 if unknown.
func (l *longMatcher) reset(p LongDistance, windowLog int, size int64, maxDist, floor int) {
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
	l.maxDist, l.floor, l.hash = min(maxDist, maxDistance), floor, 0
	if n := 1 << hashLog; cap(l.table) < n {
		l.table = make([]uint64, n)
	} else {
		l.table = l.table[:n]
		clear(l.table)
	}
}

// slide moves every position delta towards the front, dropping those that fall
// off.
func (l *longMatcher) slide(delta int) {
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

// find appends to out the long matches of the block win[start:], in order and
// without overlap, and remembers the block's positions.
func (l *longMatcher) find(win []byte, start int, out []longMatch) []longMatch {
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
				out = append(out, longMatch{uint32(from - start), uint32(n), uint32(off)})
				done = from + n
			}
		}
		copy(bucket[1:], bucket)
		bucket[0] = check<<32 | uint64(i+1)
	}
	l.hash = hash
	return out
}
