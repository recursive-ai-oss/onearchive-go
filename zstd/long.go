package zstd

import (
	"errors"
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
// content known to be shorter. A frame with a window over 128 MiB needs a decoder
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
