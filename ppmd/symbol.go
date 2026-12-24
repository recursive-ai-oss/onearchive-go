package ppmd

import (
	"errors"
	"io"

	"recursiveai.org/go/onearchive/internal/core"
)

// SymbolEncoder is the model and range coder of PPMd, one byte at a time, for
// a format that puts PPMd symbols among its own decisions. Writer and Compress
// code with the same parts; use them to simply compress.
//
// The model takes Params.Memory bytes. It is not safe for concurrent use. The
// zero value is not usable; call NewSymbolEncoder.
type SymbolEncoder struct {
	params Params
	enc    encoding
	done   bool
}

// NewSymbolEncoder returns an encoder with a new model. It fails if p is out of
// range.
func NewSymbolEncoder(p Params) (*SymbolEncoder, error) {
	p, err := p.resolve()
	if err != nil {
		return nil, err
	}
	e := &SymbolEncoder{params: p}
	e.Reset(nil)
	return e, nil
}

// Reset starts a new stream with a new model, appending to dst, which may
// already hold data of the caller's; those bytes count as waiting in Bytes.
// Reset(e.Bytes()[:0]) keeps the memory.
func (e *SymbolEncoder) Reset(dst []byte) {
	e.enc.start(e.params, dst)
	e.done = false
}

var errFinished = errors.New("ppmd: the stream is finished")

// WriteByte encodes one byte. It fails only after Finish.
func (e *SymbolEncoder) WriteByte(c byte) error {
	if e.done {
		return errFinished
	}
	if e.enc.i != nil {
		e.enc.i.encodeSymbol(int(c))
	} else {
		e.enc.h.encodeSymbol(int(c))
	}
	return nil
}

// Write encodes the bytes of p, as WriteByte does each.
func (e *SymbolEncoder) Write(p []byte) (int, error) {
	if e.done {
		return 0, errFinished
	}
	e.enc.write(p)
	return len(p), nil
}

// Finish ends the stream, with the end marker if asked, and makes the rest of
// its bytes available. Only Reset may follow.
func (e *SymbolEncoder) Finish(endMarker bool) error {
	if e.done {
		return errFinished
	}
	e.enc.finish(endMarker)
	e.done = true
	return nil
}

// Bytes returns the compressed bytes that are settled and not yet discarded.
// Some are held back until later symbols or Finish decide them. The slice is
// valid until the next call that encodes, discards or resets.
func (e *SymbolEncoder) Bytes() []byte { return *e.enc.out() }

// Discard drops the first n bytes of Bytes, after the caller has used them.
// n is bounded to what is there.
func (e *SymbolEncoder) Discard(n int) {
	out := e.enc.out()
	n = max(0, min(n, len(*out)))
	*out = (*out)[:copy(*out, (*out)[n:])]
}

// SymbolDecoder reads what a SymbolEncoder or a Writer wrote, one byte at a
// time. It reads ahead, so bytes after the data may be consumed; InputOffset
// says how many were used.
//
// The model takes Params.Memory bytes. It is not safe for concurrent use. The
// zero value is not usable; call NewSymbolDecoder.
type SymbolDecoder struct {
	dec    decoding
	params Params
	input  []byte
	err    error
}

// NewSymbolDecoder returns a decoder of data compressed with p, having read
// the start of the stream from r. It fails if p is out of range, if p.Memory is
// over Limits.MaxMemory (default 256 MiB), which is checked before allocating
// it, or if r does not start a stream. The other limits do not apply: the
// caller decides how many bytes to read.
func NewSymbolDecoder(r io.Reader, p Params, opts ...ReaderOption) (*SymbolDecoder, error) {
	p, err := p.resolve()
	if err != nil {
		return nil, err
	}
	var c readerConfig
	for _, o := range opts {
		o(&c)
	}
	if err := core.CheckMemory(c.limits, "ppmd", uint64(p.Memory), DefaultMaxMemory); err != nil {
		return nil, err
	}
	d := &SymbolDecoder{params: p, input: make([]byte, inputSize)}
	if err := d.Reset(r); err != nil {
		return nil, err
	}
	return d, nil
}

// Reset starts over on a stream from r with a new model and the same
// parameters, keeping the memory. On an error the decoder returns it until the
// next Reset.
func (d *SymbolDecoder) Reset(r io.Reader) error {
	d.dec.in = source{r: r, buf: d.input}
	if d.err = d.dec.start(d.params); d.err != nil {
		d.dec.release()
	}
	return d.err
}

// ReadByte decodes one byte. It returns io.EOF at an end marker. Data without
// one does not show where it ends: the caller must know how many bytes to read,
// and reading past them gives wrong bytes or an error. Input that ends early is
// an error matching ErrFormat and io.ErrUnexpectedEOF. An error is permanent
// until Reset.
func (d *SymbolDecoder) ReadByte() (byte, error) {
	if d.err != nil {
		return 0, d.err
	}
	var sym int
	if d.dec.i != nil {
		sym = d.dec.i.decodeSymbol()
	} else {
		sym = d.dec.h.decodeSymbol()
	}
	switch {
	case d.dec.in.overrun:
		d.err = d.dec.in.short()
	case sym >= 0:
		return byte(sym), nil
	case sym == symEnd:
		d.err = io.EOF
	default:
		d.err = d.dec.in.damage()
	}
	d.dec.release()
	return 0, d.err
}

// InputOffset returns the number of compressed bytes used since Reset.
func (d *SymbolDecoder) InputOffset() int64 { return d.dec.in.offset() }

// Finished reports whether the range coder is in the state an encoder leaves it
// in at the end of a stream. It is a check, not a proof, that decoding stopped
// where encoding did and the data was not damaged; PPMd has no checksum.
func (d *SymbolDecoder) Finished() bool {
	if d.dec.i != nil {
		return d.dec.i.rc.code == d.dec.i.rc.low
	}
	return d.dec.h != nil && d.dec.h.rc.code == 0
}
