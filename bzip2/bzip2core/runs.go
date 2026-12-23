package bzip2core

import (
	"errors"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	// blockMargin is kept free in a block: a block holds level*100000-19
	// symbols of the first stage, as the bzip2 tool's do (measured).
	blockMargin = 19
	// longestRun is the most bytes coded as one run of four and a count. The
	// tool writes no more, though a count byte could say 4 more.
	longestRun = 255
)

// RunEncoder applies the first stage of bzip2, which replaces a run of 4 to
// 255 equal bytes by four of them and a count, and cuts the result into blocks
// of at most level*100000-19 bytes, keeping each block's CRC.
//
//	for len(p) > 0 {
//		n, full := e.Write(p)
//		p = p[n:]
//		if full {
//			use(e.Block())
//			e.Next()
//		}
//	}
//	for e.Flush() {
//		use(e.Block())
//		e.Next()
//	}
//	if block, crc := e.Block(); len(block) > 0 {
//		use(block, crc)
//	}
//
// The blocks do not depend on how the input is cut into writes. The zero
// RunEncoder is not usable; call NewRunEncoder or Reset.
type RunEncoder struct {
	limit   int
	block   []byte
	crc     uint32 // of the input bytes the block stands for, not complemented
	runByte byte
	run     int  // input bytes of runByte not yet in a block
	full    bool // the run did not fit
}

// NewRunEncoder returns an encoder for a level from 1 to 9.
func NewRunEncoder(level int) (*RunEncoder, error) {
	e := new(RunEncoder)
	if err := e.Reset(level); err != nil {
		return nil, err
	}
	return e, nil
}

// Reset drops all input and sets the level, 1 to 9, keeping the memory.
func (e *RunEncoder) Reset(level int) error {
	if level < 1 || level > 9 {
		return core.Invalid(errors.New("bzip2core: the level must be from 1 to 9"))
	}
	e.limit = level*BlockUnit - blockMargin
	e.block, e.crc, e.run, e.full = e.block[:0], ^uint32(0), 0, false
	return nil
}

// Write takes input up to the point where the block can take no more, or all
// of it, and returns how much it took. full reports that the block is complete:
// take it with Block and call Next before writing the rest.
func (e *RunEncoder) Write(p []byte) (n int, full bool) {
	if e.full {
		return 0, true
	}
	i := 0
	for i < len(p) {
		b := p[i]
		if e.run > 0 && b == e.runByte {
			j, end := i+1, min(len(p), i+longestRun-e.run)
			for j < end && p[j] == b {
				j++
			}
			e.run += j - i
			i = j
			if e.run == longestRun && !e.commit() {
				return i, true
			}
			continue
		}
		if e.run > 0 && !e.commit() {
			return i, true
		}
		e.runByte, e.run = b, 1
		i++
	}
	return i, false
}

// commit moves the pending run into the block: up to three bytes as they are,
// more as four and a count, which stay in one block. It reports false, and
// marks the block full, if the run or what is left of it does not fit.
func (e *RunEncoder) commit() bool {
	b, n := e.runByte, e.run
	t := &crcTables[0]
	if n < 4 {
		for ; e.run > 0; e.run-- {
			if len(e.block) >= e.limit {
				e.full = true
				return false
			}
			e.block = append(e.block, b)
			e.crc = e.crc<<8 ^ t[byte(e.crc>>24)^b]
		}
		return true
	}
	if len(e.block)+5 > e.limit {
		e.full = true
		return false
	}
	e.block = append(e.block, b, b, b, b, byte(n-4))
	for range n {
		e.crc = e.crc<<8 ^ t[byte(e.crc>>24)^b]
	}
	e.run = 0
	return true
}

// Flush ends the run in progress, moving it into the block. It reports whether
// the block became full instead, with some of the run still to come: take the
// block, call Next and Flush again.
func (e *RunEncoder) Flush() (full bool) {
	return e.full || e.run > 0 && !e.commit()
}

// Block returns the bytes of the block so far and the CRC of the input they
// stand for. A run in progress is not in it. The slice is valid until the next
// call that changes the encoder.
func (e *RunEncoder) Block() (data []byte, crc uint32) {
	return e.block, ^e.crc
}

// Next starts the next block, which begins with whatever did not fit in this
// one.
func (e *RunEncoder) Next() {
	e.block, e.crc = e.block[:0], ^uint32(0)
	if e.full {
		e.full = false
		e.commit()
	}
}

// RunDecoder undoes the first stage: after four equal bytes comes a count of
// further copies. The zero value is ready.
type RunDecoder struct {
	last   byte
	run    int // equal bytes just seen, up to 4
	repeat int // copies of last that Decode still owes
}

// Reset forgets the run, as at the start of a block.
func (d *RunDecoder) Reset() { *d = RunDecoder{} }

// Step takes the next byte of a block and returns what it stands for: n copies
// of c. A literal is one copy of itself; a count is 0 to 255 more copies of the
// byte before it. Do not mix Step and Decode within a block.
func (d *RunDecoder) Step(b byte) (c byte, n int) {
	if d.run == 4 {
		d.run = 0
		return d.last, int(b)
	}
	if b == d.last && d.run > 0 {
		d.run++
	} else {
		d.last, d.run = b, 1
	}
	return b, 1
}

// AwaitingCount reports whether the next byte is a count. A block must not end
// here.
func (d *RunDecoder) AwaitingCount() bool { return d.run == 4 }

// Decode undoes the stage from src into dst and returns how many bytes it wrote
// and read. It stops when src is used up or dst is full; while it fills dst,
// call it again with the rest of src, which may be empty.
func (d *RunDecoder) Decode(dst, src []byte) (nDst, nSrc int) {
	for {
		fill := dst[nDst:]
		if len(fill) > d.repeat {
			fill = fill[:d.repeat]
		}
		for i := range fill {
			fill[i] = d.last
		}
		nDst += len(fill)
		d.repeat -= len(fill)
		if nSrc == len(src) || nDst == len(dst) {
			return nDst, nSrc
		}
		c, n := d.Step(src[nSrc])
		nSrc++
		if n == 1 {
			dst[nDst] = c
			nDst++
		} else {
			d.repeat = n
		}
	}
}
