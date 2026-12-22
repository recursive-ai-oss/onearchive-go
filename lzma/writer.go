package lzma

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"sync"

	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// ErrContentSize: the data written does not match the length given to WithContentSize.
var ErrContentSize = errors.New("lzma: data does not match the declared size")

func header(c lzmacore.Config, size int64) []byte {
	h, _ := Properties{LC: c.LC, LP: c.LP, PB: c.PB, DictionarySize: c.DictionarySize}.Append(make([]byte, 0, headerSize))
	n := uint64(math.MaxUint64)
	if size >= 0 {
		n = uint64(size)
	}
	return binary.LittleEndian.AppendUint64(h, n)
}

// Writer compresses one LZMA stream: a .lzma file from NewWriter, a bare stream
// from NewRawWriter. LZMA has no flush: output follows the input at a distance,
// and Close writes the rest. It is not safe for concurrent use.
type Writer struct {
	config  lzmacore.Config
	size    int64 // declared; -1 if not
	marker  bool
	raw     bool
	w       io.Writer
	enc     lzmacore.Encoder
	written int64
	open    bool
	err     error
}

func newWriter(w io.Writer, preset int, raw bool, opts []WriterOption) (*Writer, error) {
	c, o, err := resolve(preset, opts)
	if err != nil {
		return nil, err
	}
	z := &Writer{config: c, raw: raw, size: -1, marker: o.EndMarker}
	if o.HasSize {
		z.size = o.Size
	}
	z.Reset(w)
	return z, nil
}

// NewWriter returns a Writer of a .lzma file at a preset from 0, the fastest,
// to 9; DefaultPreset is 6. Close must be called.
func NewWriter(w io.Writer, preset int, opts ...WriterOption) (*Writer, error) {
	return newWriter(w, preset, false, opts)
}

// NewRawWriter returns a Writer of a bare LZMA stream, as 7z and zip files hold
// them; store what Properties returns with it. The stream ends with a marker
// unless WithContentSize is given.
func NewRawWriter(w io.Writer, preset int, opts ...WriterOption) (*Writer, error) {
	return newWriter(w, preset, true, opts)
}

// Reset starts a new stream on w with the same preset and options.
func (z *Writer) Reset(w io.Writer) {
	z.w, z.written, z.open, z.err = w, 0, true, nil
	_ = z.enc.Reset(z.config) // resolved, so in range
	if !z.raw {
		rc := z.enc.Range()
		rc.Reset(append(rc.Bytes(), header(z.config, z.size)...))
	}
}

// Properties returns what a decoder of a bare stream needs.
func (z *Writer) Properties() Properties {
	c := z.config
	return Properties{LC: c.LC, LP: c.LP, PB: c.PB, DictionarySize: c.DictionarySize}
}

func (z *Writer) emit() {
	if out := z.enc.Range().Bytes(); len(out) > 0 && z.err == nil {
		_, z.err = z.w.Write(out)
		z.enc.Range().Discard()
	}
}

// Write implements io.Writer. An error is permanent until Reset.
func (z *Writer) Write(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	if z.err != nil {
		return 0, z.err
	}
	if z.size >= 0 && int64(len(p)) > z.size-z.written {
		z.err = fmt.Errorf("%w: more than %d bytes written", ErrContentSize, z.size)
		return 0, z.err
	}
	n := 0
	for n < len(p) && z.err == nil {
		k := z.enc.Fill(p[n:])
		n += k
		z.written += int64(k)
		for z.enc.EncodeLZMA(false) && z.err == nil {
			z.emit()
		}
	}
	return n, z.err
}

// Close ends the stream and writes what is left of it. It does not close the
// underlying writer. A Writer that has been closed stays closed until Reset.
func (z *Writer) Close() error {
	if !z.open {
		return z.err
	}
	z.open = false
	if z.err != nil {
		return z.err
	}
	if z.size >= 0 && z.written != z.size {
		z.err = fmt.Errorf("%w: %d bytes written of %d", ErrContentSize, z.written, z.size)
		return z.err
	}
	for z.enc.EncodeLZMA(true) && z.err == nil {
		z.emit()
	}
	z.enc.FinishLZMA(z.marker || z.size < 0)
	z.emit()
	return z.err
}

// encoders are kept between one-call compressions: their tables are large.
var encoders = sync.Pool{New: func() any { return new(lzmacore.Encoder) }}

func compress(dst, src []byte, c lzmacore.Config, head []byte, marker bool) []byte {
	e := encoders.Get().(*lzmacore.Encoder)
	defer encoders.Put(e)
	_ = e.Reset(c)
	rc := e.Range()
	rc.Reset(append(rc.Bytes(), head...))
	take := func() {
		dst = append(dst, rc.Bytes()...)
		rc.Discard()
	}
	for len(src) > 0 {
		src = src[e.Fill(src):]
		for e.EncodeLZMA(false) {
			take()
		}
	}
	for e.EncodeLZMA(true) {
		take()
	}
	e.FinishLZMA(marker)
	take()
	return dst
}

func checkSize(o writerOptions, src []byte) error {
	if o.HasSize && o.Size != int64(len(src)) {
		return fmt.Errorf("%w: %d bytes given of %d", ErrContentSize, len(src), o.Size)
	}
	return nil
}

// Compress appends src to dst as a .lzma file at a preset from 0 to 9 and
// returns the extended slice. The header records the length of src, so there is
// no end marker unless WithEndMarker asks for one. The output is the same as a
// Writer given WithContentSize writes. On error it returns dst as it was passed. It is
// safe for concurrent use.
func Compress(dst, src []byte, preset int, opts ...WriterOption) ([]byte, error) {
	c, o, err := resolve(preset, opts)
	if err == nil {
		err = checkSize(o, src)
	}
	if err != nil {
		return dst, err
	}
	return compress(dst, src, c, header(c, int64(len(src))), o.EndMarker), nil
}

// CompressRaw appends src to dst as a bare LZMA stream and returns the extended
// slice and the properties a decoder needs, along with the length of src or,
// with WithEndMarker, without it.
func CompressRaw(dst, src []byte, preset int, opts ...WriterOption) ([]byte, Properties, error) {
	c, o, err := resolve(preset, opts)
	if err == nil {
		err = checkSize(o, src)
	}
	if err != nil {
		return dst, Properties{}, err
	}
	p := Properties{LC: c.LC, LP: c.LP, PB: c.PB, DictionarySize: c.DictionarySize}
	return compress(dst, src, c, nil, o.EndMarker), p, nil
}
