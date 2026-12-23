package filter

import (
	"fmt"

	"recursiveai.org/go/onearchive/internal/core"
)

// MaxDistance is the largest distance of a Delta filter; the smallest is 1.
const MaxDistance = 256

// Delta is the Delta filter, in one direction: each byte is stored as its
// difference from the byte distance places before it, the bytes before the
// stream counting as zero.
type Delta struct {
	encode   bool
	distance int
	n        uint8      // next place in history
	history  [256]uint8 // the last 256 bytes of plain data, as a ring
}

// NewDeltaEncoder returns the filter used before compression, for a distance of
// 1 to MaxDistance bytes, typically the size of a sample or a record.
func NewDeltaEncoder(distance int) (*Delta, error) { return newDelta(true, distance) }

// NewDeltaDecoder returns the filter that undoes NewDeltaEncoder's.
func NewDeltaDecoder(distance int) (*Delta, error) { return newDelta(false, distance) }

func newDelta(encode bool, distance int) (*Delta, error) {
	if distance < 1 || distance > MaxDistance {
		return nil, core.Invalid(fmt.Errorf("filter: delta distance %d is not between 1 and %d", distance, MaxDistance))
	}
	return &Delta{encode: encode, distance: distance}, nil
}

// Reset makes the filter ready for a new stream.
func (d *Delta) Reset() { d.n, d.history = 0, [256]uint8{} }

// Convert implements Converter. It converts all of b.
func (d *Delta) Convert(b []byte) int {
	n, back := d.n, uint8(d.distance) // 256 is 0: the place about to be overwritten
	if d.encode {
		for i, c := range b {
			b[i] = c - d.history[n-back]
			d.history[n] = c
			n++
		}
	} else {
		for i, c := range b {
			c += d.history[n-back]
			b[i], d.history[n] = c, c
			n++
		}
	}
	d.n = n
	return len(b)
}
