package lzmacore

import (
	"encoding/binary"
	"fmt"
	"math"

	"recursiveai.org/go/onearchive/internal/core"
)

const (
	// step bounds the output of one Decode, so that the caller is served while
	// a long stream is decoded.
	step      = 1 << 16
	minWindow = 1 << 16
)

// Status says why a Decoder stopped.
type Status uint8

// The statuses. The first four leave the Decoder able to go on or at a proper
// end; after any other but StatusNotStarted it takes a new range coder, with
// StartRange, before it decodes again.
const (
	// StatusMore: there may be more to decode from what was given.
	StatusMore Status = iota
	// StatusNeedInput: too little input is left for a symbol; pass what was
	// not used again, with more after it.
	StatusNeedInput
	// StatusEnd: the declared size is reached and the range coder is finished.
	StatusEnd
	// StatusMarker: the end marker was read.
	StatusMarker
	// StatusOverrun: the data goes on past the declared size.
	StatusOverrun
	// StatusDistance: a match reaches before the data or the dictionary.
	StatusDistance
	// StatusLength: a match runs past the declared size.
	StatusLength
	// StatusTruncated: the input ended inside a symbol.
	StatusTruncated
	// StatusNotStarted: StartRange has not been called.
	StatusNotStarted
)

var statusNames = [...]string{"more", "need input", "end", "end marker", "overrun",
	"bad distance", "bad length", "truncated", "not started"}

func (s Status) String() string {
	if int(s) < len(statusNames) {
		return statusNames[s]
	}
	return fmt.Sprintf("Status(%d)", uint8(s))
}

// Decoder is the symbol decoder of LZMA and its window: it turns range coded
// data into bytes, for a caller that reads the framing around it, such as LZMA2
// chunks. To read LZMA or LZMA2 data, use package lzma.
//
// Use it in this order: Reset with the dictionary size, SetProperties, then for
// each range coded stream StartRange, SetSize and Decode until it is done. The
// dictionary and the model carry over from one stream to the next unless reset.
// Buffers are kept, so a Decoder can be used again after Reset.
type Decoder struct {
	// The window. buf[pos] is written next: a ring as large as the dictionary,
	// grown as data arrives, or, after SetOutput, the output itself.
	buf    []byte
	store  []byte // the ring's storage, kept between streams
	pos    int
	oneOff bool  // buf is the output and never wraps
	first  int   // where the output of a one-off decode starts
	ring   int   // length at which the ring wraps
	hint   int64 // input size, to size a one-off output

	model Model
	// wide holds the literal contexts, each made when first used, in place of
	// model.Literal when lc+lp is above flatLiterals. It is nil otherwise.
	wide               []*[LiteralSize]uint16
	lc, lpMask, pbMask uint32
	state              uint32
	rep0, rep1         uint32
	rep2, rep3         uint32
	rng, code          uint32
	prev               byte
	pending            int   // rest of a match that did not fit
	held               bool  // the literal in prev did not fit
	hist               int64 // bytes since the dictionary was reset
	dictSize           uint32
	size               int64 // still to come from this stream; -1 if it ends with a marker
	expect             int64 // at most this much is still to come at all; -1 if unknown
	props, started     bool
}

// Reset starts over with an empty dictionary of the given size, at least 4096
// bytes; the window grows to it as data arrives. The properties, the expected
// size and the output set before are forgotten.
func (d *Decoder) Reset(dictionarySize uint32) {
	d.dictSize = max(dictionarySize, MinDictionarySize)
	d.ring = int(min(int64(d.dictSize), math.MaxInt))
	d.pos, d.oneOff, d.first = 0, false, 0
	d.buf = d.store[:min(cap(d.store), d.ring)]
	d.hist, d.prev, d.size, d.expect, d.props = 0, 0, -1, -1, false
	d.abandon()
}

// abandon drops the range coder and what refers back into the window.
func (d *Decoder) abandon() {
	d.state, d.rep0, d.rep1, d.rep2, d.rep3 = 0, 0, 0, 0, 0
	d.pending, d.held, d.started = 0, false, false
}

// ResetDictionary makes the data decoded so far unreachable, and resets the
// state and the probabilities with it, as LZMA2 does.
func (d *Decoder) ResetDictionary() {
	d.hist, d.prev = 0, 0
	d.ResetState()
}

// ResetState forgets the probabilities, the coder state and the repeated
// distances. The dictionary is kept.
func (d *Decoder) ResetState() {
	if d.props {
		d.resetModel(int(d.lc), bitsSet(d.lpMask))
	}
	d.state, d.rep0, d.rep1, d.rep2, d.rep3 = 0, 0, 0, 0, 0
	d.pending, d.held = 0, false
}

// flatLiterals is the largest lc+lp whose literal contexts are all set up
// together: 24 KiB, which every LZMA2 stream stays within.
const flatLiterals = 4

// resetModel makes every probability even. The literal tables of the widest
// properties are 6 MiB, which a short stream would hardly touch, so those are
// set up context by context as the data asks for them.
func (d *Decoder) resetModel(lc, lp int) {
	if lc+lp <= flatLiterals {
		d.wide = nil
		d.model.Reset(lc, lp)
		return
	}
	d.model.Reset(0, 0)
	if n := 1 << (lc + lp); cap(d.wide) < n {
		d.wide = make([]*[LiteralSize]uint16, n)
	} else {
		d.wide = d.wide[:n]
		clear(d.wide)
	}
}

func newLiteralContext() *[LiteralSize]uint16 {
	p := new([LiteralSize]uint16)
	initProbs(p[:])
	return p
}

func bitsSet(mask uint32) int {
	n := 0
	for ; mask != 0; mask >>= 1 {
		n++
	}
	return n
}

// SetProperties sets the literal context bits (0 to 8), literal position bits
// (0 to 4) and position bits (0 to 4), and resets the state as ResetState does.
func (d *Decoder) SetProperties(lc, lp, pb int) error {
	if lc < 0 || lc > 8 || lp < 0 || lp > 4 || pb < 0 || pb > 4 {
		return core.Invalid(fmt.Errorf("lzmacore: lc, lp, pb %v out of range", [3]int{lc, lp, pb}))
	}
	d.lc, d.lpMask, d.pbMask, d.props = uint32(lc), 1<<lp-1, 1<<pb-1, true
	d.ResetState()
	return nil
}

// Properties returns what SetProperties set.
func (d *Decoder) Properties() (lc, lp, pb int) {
	return int(d.lc), bitsSet(d.lpMask), bitsSet(d.pbMask)
}

// StartRange begins a range coded stream from its first five bytes, which the
// caller does not pass to Decode. It fails unless there are five, the first is
// zero, and Reset and SetProperties have been called.
func (d *Decoder) StartRange(head []byte) error {
	if !d.props || d.ring == 0 {
		return &FormatError{Format: "lzma", Expected: "properties before the range coder data"}
	}
	if len(head) < 5 || head[0] != 0 {
		return &FormatError{Format: "lzma", Expected: "five bytes of range coder data beginning with zero"}
	}
	d.rng, d.code, d.started = 0xFFFFFFFF, binary.BigEndian.Uint32(head[1:]), true
	return nil
}

// SetSize declares the number of bytes the current stream still has to give;
// a negative n, the default, means that only an end marker ends it.
func (d *Decoder) SetSize(n int64) { d.size = max(n, -1) }

// Size is what SetSize declared, less what has been decoded since; -1 if it
// declared nothing.
func (d *Decoder) Size() int64 { return d.size }

// Expect says how many more bytes are to be decoded at most, over any number of
// streams, so that no more memory than that is taken; negative means unknown,
// the default. It is a hint: data that goes on is still decoded.
func (d *Decoder) Expect(n int64) {
	d.expect = max(n, -1)
	if n >= 0 && d.pos == 0 && !d.oneOff {
		d.ring = int(min(int64(d.ring), max(n, MinDictionarySize)))
		d.buf = d.buf[:min(len(d.buf), d.ring)]
	}
}

// SetOutput makes the Decoder append to dst instead of using a window of its
// own, which saves a copy when the whole of the data is wanted in one slice.
// The dictionary starts empty. inputSize, if known, sizes the first
// allocation. Call it after Reset and before decoding.
func (d *Decoder) SetOutput(dst []byte, inputSize int) {
	d.oneOff, d.first, d.pos = true, len(dst), len(dst)
	d.buf = dst[:cap(dst)]
	d.hint = int64(inputSize)
	d.hist, d.prev, d.pending, d.held = 0, 0, 0, false
}

// Output returns the window up to the last byte decoded: after SetOutput, dst
// with all the data appended. Without it, only its last bytes, as many as the
// calls since then returned, are of use.
func (d *Decoder) Output() []byte { return d.buf[:d.pos] }

// Release drops the reference to the slice given to SetOutput. Reset is needed
// before further use.
func (d *Decoder) Release() {
	if d.oneOff {
		d.buf, d.oneOff, d.pos, d.ring = nil, false, 0, 0
	}
	d.abandon()
}

// Position is the number of bytes decoded or stored since the dictionary was
// reset.
func (d *Decoder) Position() int64 { return d.hist }

// Pending is the number of bytes of a match that the last call had no room for
// and the next will write first.
func (d *Decoder) Pending() int { return d.pending }

// Finished reports whether the range coder is where a stream may end.
func (d *Decoder) Finished() bool { return d.code == 0 }

// makeRoom grows or wraps a full window. It is called before output is written
// in a call, so nothing of the call is lost by wrapping.
func (d *Decoder) makeRoom() {
	if d.pos < len(d.buf) {
		return
	}
	if d.size == 0 {
		return // only the end is left
	}
	if d.oneOff {
		want := max(int64(d.pos-d.first), minWindow)
		if d.pos == d.first {
			want = max(want, 16*min(d.hint, 1<<22))
		}
		if d.expect > 0 {
			want = min(want, d.expect)
		}
		want = min(want, int64(math.MaxInt-d.pos))
		buf := make([]byte, d.pos+int(want))
		copy(buf, d.buf[:d.pos])
		d.buf = buf
		return
	}
	if d.expect == 0 {
		// More came than was expected: the window is the dictionary after all.
		// Nothing has been overwritten yet.
		d.ring = int(min(int64(d.dictSize), math.MaxInt))
	}
	if len(d.buf) >= d.ring {
		d.pos = 0
		return
	}
	n := int(min(int64(d.ring), max(2*int64(len(d.buf)), minWindow)))
	if cap(d.store) < n {
		s := make([]byte, n)
		copy(s, d.buf[:d.pos])
		d.store = s
	}
	d.buf = d.store[:n]
}

// bound sets what a run may write: at most most bytes.
func (d *Decoder) bound(most int) run {
	p := run{limit: len(d.buf), end: math.MaxInt64}
	if d.size >= 0 {
		p.end = d.hist + min(d.size, math.MaxInt64-d.hist)
	}
	if d.size >= 0 && d.size <= int64(p.limit-d.pos) {
		p.limit, p.hard, p.sized = d.pos+int(d.size), true, true
	}
	if most = min(most, step); p.limit-d.pos > most {
		p.limit, p.hard, p.sized = d.pos+most, false, false
	}
	p.soft = d.oneOff && d.pos == len(d.buf) && !p.hard
	return p
}

// count takes n decoded bytes off what is to come.
func (d *Decoder) count(n int64) {
	if d.size >= 0 {
		d.size -= n
	}
	if d.expect >= 0 {
		d.expect = max(d.expect-n, 0)
	}
}

// Decode decodes from src, the range coder's data after its first five bytes
// and what earlier calls used of it. It writes at most most bytes, and at most
// 64 KiB, and returns them as out, a part of the window that stays valid until
// the next call; used is the part of src that is done with. What did not fit,
// the next call writes; math.MaxInt for most leaves only the 64 KiB. final
// says that nothing follows src. Without it, Decode returns StatusNeedInput
// while fewer than LookAhead bytes are left.
func (d *Decoder) Decode(src []byte, final bool, most int) (out []byte, used int, status Status) {
	if !d.started {
		return nil, 0, StatusNotStarted
	}
	most = max(most, 0)
	// An output that is exactly full may only need the end marker read.
	if !d.oneOff || d.size >= 0 || d.held || d.pending > 0 {
		d.makeRoom()
	}
	p := d.bound(most)
	p.in, p.final = src, final
	from, before := d.pos, d.hist
	status, used = d.decode(p)
	out = d.buf[from:d.pos]
	d.count(d.hist - before)
	if status >= StatusOverrun {
		d.abandon()
	}
	return out, used, status
}

// Store adds bytes that are not coded, such as an LZMA2 stored chunk, to the
// output and the dictionary. It takes as much of p as the window, the declared
// size and most allow in one call, at most 64 KiB, and returns the copy of it
// in the window, as Decode returns its output. An empty result for a p that is
// not empty means that most or the size is used up, that a match is still
// pending or that Reset has not been called.
func (d *Decoder) Store(p []byte, most int) []byte {
	if d.ring == 0 || d.pending > 0 || d.held {
		return nil
	}
	d.makeRoom()
	n := min(len(p), len(d.buf)-d.pos, most, step)
	if d.size >= 0 {
		n = int(min(int64(n), d.size))
	}
	if n <= 0 {
		return nil
	}
	from := d.pos
	d.pos += copy(d.buf[from:from+n], p)
	d.prev = d.buf[d.pos-1]
	d.hist += int64(n)
	d.count(int64(n))
	return d.buf[from:d.pos]
}
