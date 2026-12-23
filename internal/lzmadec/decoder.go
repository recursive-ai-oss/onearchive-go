package lzmadec

import (
	"encoding/binary"
	"io"
	"math"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// Decoder decodes one LZMA stream or one LZMA2 chunk sequence from an Input:
// it reads the framing around lzmacore.Decoder. The zero value is ready for
// StartLZMA or StartLZMA2 and can be started any number of times; it keeps its
// buffers.
type Decoder struct {
	core   lzmacore.Decoder
	in     *Input
	meter  *core.Meter
	format string
	err    error

	size                int64 // of an LZMA stream; -1 if there is none
	oneOff              bool
	started             bool // the range decoder of an LZMA stream is set up
	lzma2               bool
	needDict, needProps bool
	chunk               []byte // unused data of the current chunk
	stored              bool
	n                   int // bytes this call of Next has written
}

func (d *Decoder) start(in *Input, meter *core.Meter, format string, dictSize uint32) {
	d.in, d.meter, d.format, d.err = in, meter, format, nil
	d.core.Reset(dictSize)
	d.chunk, d.oneOff, d.started, d.lzma2, d.size, d.n = nil, false, false, false, -1, 0
}

// StartLZMA prepares for a raw LZMA stream that begins at the next byte of in.
// The properties must be in range. size is the uncompressed size, or -1 for a
// stream that ends with a marker. meter counts the output.
func (d *Decoder) StartLZMA(in *Input, meter *core.Meter, format string, lc, lp, pb int, dictSize uint32, size int64) {
	d.start(in, meter, format, dictSize)
	if err := d.core.SetProperties(lc, lp, pb); err != nil {
		d.err = d.invalid("properties in range")
	}
	if size >= 0 {
		d.size = size
		d.core.SetSize(size)
		// No distance can reach past the data.
		d.core.Expect(size)
	}
}

// StartLZMA2 prepares for LZMA2 chunks that begin at the next byte of in.
func (d *Decoder) StartLZMA2(in *Input, meter *core.Meter, format string, dictSize uint32) {
	d.start(in, meter, format, dictSize)
	d.core.SetSize(0) // nothing is due until a chunk says so
	d.lzma2, d.needDict, d.needProps = true, true, true
}

// SetOutput makes a started Decoder append to dst instead of using a window of
// its own. inputSize, if known, sizes the first allocation. Output returns the
// result.
func (d *Decoder) SetOutput(dst []byte, inputSize int) {
	d.oneOff = true
	d.core.SetOutput(dst, inputSize)
	// The output is not grown past what the meter or the stream allows.
	expect := d.most()
	if d.size >= 0 {
		expect = int(min(int64(expect), d.size))
	}
	d.core.Expect(int64(expect))
}

// Output returns dst of SetOutput with the data decoded so far appended.
func (d *Decoder) Output() []byte { return d.core.Output() }

// Release drops the references to the caller's data.
func (d *Decoder) Release() {
	d.in, d.meter, d.chunk, d.err = nil, nil, nil, nil
	d.core.Release()
}

// most is what this call of Next may still write: one byte over what the meter
// allows, so that data past the limit is seen.
func (d *Decoder) most() int {
	return int(min(d.meter.Room()-int64(d.n), math.MaxInt-1)) + 1
}

// over reports the limit once the output has passed it.
func (d *Decoder) over() error {
	if int64(d.n) <= d.meter.Room() {
		return nil
	}
	return d.meter.Add(d.n, d.in.Offset())
}

// Next decodes more data and returns it: a part of the window, valid until the
// next call. After the last data it returns io.EOF. It returns what it has
// before waiting for input.
func (d *Decoder) Next() ([]byte, error) {
	if d.err != nil {
		return nil, d.err
	}
	d.n = 0
	if d.lzma2 {
		d.err = d.stepLZMA2()
	} else {
		d.err = d.stepLZMA()
	}
	if d.n > 0 {
		if err := d.meter.Add(d.n, d.in.Offset()); err != nil {
			d.err = err
			return nil, err
		}
		out := d.core.Output()
		return out[len(out)-d.n:], nil
	}
	return nil, d.err
}

func (d *Decoder) invalid(expected string) error {
	return &core.FormatError{Format: d.format, Offset: d.in.Offset(), Expected: expected}
}

func (d *Decoder) truncated(expected string) error {
	if err := d.in.Err(); err != nil {
		return err
	}
	return &core.FormatError{Format: d.format, Offset: d.in.Offset() + int64(len(d.in.Bytes())),
		Expected: expected, Err: io.ErrUnexpectedEOF}
}

// fail turns a status that is always an error into one.
func (d *Decoder) fail(st lzmacore.Status) error {
	switch st {
	case lzmacore.StatusDistance:
		return d.invalid("a match distance within the data and the dictionary")
	case lzmacore.StatusLength:
		return d.invalid("a match that ends within the declared size")
	case lzmacore.StatusMarker:
		return d.invalid("no end marker inside a chunk")
	}
	return d.invalid("range coder data")
}

func (d *Decoder) chunkHeader() error {
	if !d.in.Fill(1) {
		return d.truncated("a chunk or the end byte")
	}
	control := d.in.Bytes()[0]
	switch {
	case control == 0:
		d.in.Advance(1)
		return io.EOF
	case control > 2 && control < 0x80:
		return d.invalid("a chunk control byte")
	}
	header := 3
	if control >= 0x80 {
		header = 5
		if control >= 0xC0 {
			header = 6
		}
	}
	if !d.in.Fill(header) {
		return d.truncated("a chunk header")
	}
	h := d.in.Bytes()
	data := int(binary.BigEndian.Uint16(h[1:])) + 1
	d.stored = control < 0x80
	mode := int(control >> 5 & 3)
	unpacked := data
	if !d.stored {
		unpacked = int(control&0x1F)<<16 + data
		data = int(binary.BigEndian.Uint16(h[3:])) + 1
	}
	if control == 1 || control >= 0xE0 {
		d.core.ResetDictionary()
		d.needDict, d.needProps = false, true
	} else if d.needDict {
		return d.invalid("a dictionary reset in the first chunk")
	}
	if !d.stored {
		if mode >= 2 {
			b := h[5]
			if b >= 9*5*5 {
				return d.invalid("a properties byte below 225")
			}
			lc, lp, pb := int(b%9), int(b/9%5), int(b/45)
			if lc+lp > 4 {
				return d.invalid("lc + lp of at most 4")
			}
			if err := d.core.SetProperties(lc, lp, pb); err != nil {
				return d.invalid("properties in range")
			}
			d.needProps = false
		} else if d.needProps {
			return d.invalid("properties in the first LZMA chunk after a dictionary reset")
		}
		// A chunk without a state reset goes on from the last LZMA chunk, also
		// across stored chunks, which add to the dictionary and change nothing
		// else in the decoder.
		if mode >= 1 {
			d.core.ResetState()
		}
	}
	if !d.in.Fill(header + data) {
		return d.truncated("the data of a chunk")
	}
	d.chunk = d.in.Bytes()[header : header+data]
	if !d.stored {
		if len(d.chunk) < 5 {
			return d.invalid("a chunk of at least 5 bytes of range coder data")
		}
		if err := d.startRange(d.chunk); err != nil {
			return err
		}
		d.chunk = d.chunk[5:]
	}
	d.core.SetSize(int64(unpacked))
	d.in.Advance(header + data)
	return nil
}

func (d *Decoder) stepLZMA2() error {
	for {
		if d.core.Size() == 0 {
			if d.n > 0 {
				// Serve the caller before waiting for the next chunk.
				return nil
			}
			if err := d.chunkHeader(); err != nil {
				return err
			}
		}
		if d.stored {
			out := d.core.Store(d.chunk, d.most())
			d.chunk = d.chunk[len(out):]
			d.n += len(out)
			return d.over()
		}
		out, used, st := d.core.Decode(d.chunk, true, d.most())
		d.chunk = d.chunk[used:]
		d.n += len(out)
		if err := d.over(); err != nil {
			return err
		}
		switch st {
		case lzmacore.StatusMore:
			return nil
		case lzmacore.StatusEnd:
			if len(d.chunk) != 0 {
				return d.invalid("a chunk whose data ends with its output")
			}
			if d.n > 0 {
				return nil
			}
		case lzmacore.StatusOverrun:
			return d.invalid("the end of a chunk at its declared size")
		case lzmacore.StatusTruncated:
			return d.invalid("a chunk with all of its data")
		default:
			return d.fail(st)
		}
	}
}

// startRange reads the five bytes that begin the range coder's data.
func (d *Decoder) startRange(b []byte) error {
	if err := d.core.StartRange(b); err != nil {
		return d.invalid("a zero byte at the start of the range coder data")
	}
	return nil
}

func (d *Decoder) stepLZMA() error {
	if !d.started {
		if !d.in.Fill(5) {
			return d.truncated("the first bytes of the range coder data")
		}
		if err := d.startRange(d.in.Bytes()); err != nil {
			return err
		}
		d.in.Advance(5)
		d.started = true
	}
	for {
		if len(d.in.Bytes()) < lzmacore.LookAhead && !d.in.Ended() {
			if d.n > 0 {
				return nil
			}
			d.in.Fill(lzmacore.LookAhead)
		}
		out, used, st := d.core.Decode(d.in.Bytes(), d.in.Ended(), d.most())
		d.in.Advance(used)
		d.n += len(out)
		if err := d.over(); err != nil {
			return err
		}
		switch st {
		case lzmacore.StatusNeedInput:
		case lzmacore.StatusMore:
			return nil
		case lzmacore.StatusEnd:
			return io.EOF
		case lzmacore.StatusMarker:
			if d.core.Size() > 0 {
				return d.invalid("the declared size before the end marker")
			}
			if !d.core.Finished() {
				return d.invalid("a finished range coder at the end marker")
			}
			return io.EOF
		case lzmacore.StatusOverrun:
			return d.invalid("the end of the data at its declared size")
		case lzmacore.StatusTruncated:
			return d.truncated("more compressed data")
		default:
			return d.fail(st)
		}
	}
}
