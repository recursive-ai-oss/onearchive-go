package lzma

import (
	"fmt"
	"io"
	"io/fs"
	"runtime"
	"sync"
	"sync/atomic"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// LZMA2Writer compresses to a sequence of LZMA2 chunks. It is not safe for
// concurrent use.
type LZMA2Writer struct {
	config lzmacore.Config
	w      io.Writer
	open   bool
	err    error

	enc lzmacore.Encoder
	out []byte // chunks not yet written

	jobSize int
	job     []byte        // input of the next job
	jobs    []chan []byte // results, in order
}

func lzma2Settings(preset int, opts []WriterOption) (lzmacore.Config, writerOptions, error) {
	c, o, err := resolve(preset, opts)
	if err == nil && c.LC+c.LP > 4 {
		err = core.Invalid(fmt.Errorf("lzma2: lc %d + lp %d is over 4", c.LC, c.LP))
	}
	return c, o, err
}

// NewLZMA2Writer returns a writer of chunks at a preset from 0 to 9. Close must
// be called; it writes the end byte.
func NewLZMA2Writer(w io.Writer, preset int, opts ...WriterOption) (*LZMA2Writer, error) {
	c, o, err := lzma2Settings(preset, opts)
	if err != nil {
		return nil, err
	}
	z := &LZMA2Writer{config: c, jobSize: o.JobSize}
	z.Reset(w)
	return z, nil
}

// Reset starts a new sequence on w with the same preset and options.
func (z *LZMA2Writer) Reset(w io.Writer) {
	z.w, z.open, z.err = w, true, nil
	z.out, z.job, z.jobs = z.out[:0], z.job[:0], nil
	if z.jobSize == 0 {
		_ = z.enc.Reset(z.config) // resolved, so in range
	}
}

// Property returns the dictionary property byte a decoder needs; see
// DictionarySize.
func (z *LZMA2Writer) Property() byte { return DictionaryProperty(z.config.DictionarySize) }

func (z *LZMA2Writer) emit(chunks []byte) {
	if len(chunks) > 0 && z.err == nil {
		_, z.err = z.w.Write(chunks)
	}
}

// encode runs the encoder as far as it goes.
func (z *LZMA2Writer) encode(final bool) {
	for {
		var more bool
		z.out, more = z.enc.EncodeLZMA2(z.out, final)
		z.emit(z.out)
		z.out = z.out[:0]
		if !more || z.err != nil {
			return
		}
	}
}

// compressJob compresses src on its own to chunks without an end byte.
func compressJob(c lzmacore.Config, dst, src []byte) []byte {
	e := encoders.Get().(*lzmacore.Encoder)
	defer encoders.Put(e)
	_ = e.Reset(c)
	var more bool
	for len(src) > 0 {
		src = src[e.Fill(src):]
		for more = true; more; {
			dst, more = e.EncodeLZMA2(dst, false)
		}
	}
	for more = true; more; {
		dst, more = e.EncodeLZMA2(dst, true)
	}
	return dst
}

// startJob hands the gathered input to a goroutine, and writes finished jobs
// while more than the given number are under way.
func (z *LZMA2Writer) startJob(under int) {
	if len(z.job) > 0 {
		result := make(chan []byte, 1)
		go func(c lzmacore.Config, data []byte) { result <- compressJob(c, nil, data) }(z.config, z.job)
		z.jobs = append(z.jobs, result)
		z.job = nil
	}
	for len(z.jobs) > under {
		z.emit(<-z.jobs[0])
		z.jobs = z.jobs[1:]
	}
}

// Write implements io.Writer. An error is permanent until Reset.
func (z *LZMA2Writer) Write(p []byte) (int, error) {
	if !z.open {
		return 0, fs.ErrClosed
	}
	n := 0
	for n < len(p) && z.err == nil {
		if z.jobSize == 0 {
			n += z.enc.Fill(p[n:])
			z.encode(false)
			continue
		}
		k := min(len(p)-n, z.jobSize-len(z.job))
		z.job = append(z.job, p[n:n+k]...)
		n += k
		if len(z.job) == z.jobSize {
			z.startJob(runtime.GOMAXPROCS(0))
		}
	}
	return n, z.err
}

// Flush writes everything written so far as whole chunks, which a decoder can
// decode at once. It costs some compression, and where it falls is part of the
// output. It does not flush the underlying writer.
func (z *LZMA2Writer) Flush() error {
	if !z.open {
		return fs.ErrClosed
	}
	if z.err == nil {
		if z.jobSize == 0 {
			z.encode(true)
		} else {
			z.startJob(0)
		}
	}
	return z.err
}

// Close flushes and writes the end byte. It does not close the underlying
// writer. A writer that has been closed stays closed until Reset.
func (z *LZMA2Writer) Close() error {
	if !z.open {
		return z.err
	}
	err := z.Flush()
	z.open = false
	if err == nil {
		z.emit([]byte{0})
	}
	return z.err
}

// CompressLZMA2 appends src to dst as LZMA2 chunks and their end byte, and
// returns the extended slice and the dictionary property byte. The output is
// the same as an LZMA2Writer writes without flushes. On error it returns dst as
// it was passed. It is safe for concurrent use.
func CompressLZMA2(dst, src []byte, preset int, opts ...WriterOption) ([]byte, byte, error) {
	c, o, err := lzma2Settings(preset, opts)
	if err != nil {
		return dst, 0, err
	}
	if o.JobSize == 0 || len(src) <= o.JobSize {
		dst = compressJob(c, dst, src)
	} else {
		results := make([][]byte, (len(src)-1)/o.JobSize+1)
		var next atomic.Int64
		var wg sync.WaitGroup
		for range min(runtime.GOMAXPROCS(0), len(results)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := int(next.Add(1)) - 1; i < len(results); i = int(next.Add(1)) - 1 {
					piece := src[i*o.JobSize:]
					results[i] = compressJob(c, nil, piece[:min(len(piece), o.JobSize)])
				}
			}()
		}
		wg.Wait()
		for _, r := range results {
			dst = append(dst, r...)
		}
	}
	return append(dst, 0), DictionaryProperty(c.DictionarySize), nil
}
