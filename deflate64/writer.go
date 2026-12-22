package deflate64

import (
	"io"

	"recursiveai.org/go/onearchive/internal/deflate"
)

// Compression levels. 0 stores the data, 1 is the fastest, 9 the smallest. Any
// other value is an error.
const (
	NoCompression   = 0
	BestSpeed       = 1
	DefaultLevel    = 6
	BestCompression = 9
)

// Writer compresses to an io.Writer, one stream from NewWriter or Reset to
// Close. It buffers up to 128 KiB of input (512 KiB at levels 7 to 9), and the
// same bytes come out however the input is cut into calls of Write. An error of
// the underlying writer is permanent until Reset. It is not safe for concurrent
// use, and the zero Writer cannot be used.
type Writer struct{ w deflate.Writer }

// NewWriter returns a Writer on w at a level from 0 to 9.
func NewWriter(w io.Writer, level int) (*Writer, error) {
	z := &Writer{}
	if err := z.w.Init(deflate.Raw64, w, level, deflate.EncodeOptions{}); err != nil {
		return nil, err
	}
	return z, nil
}

// Reset starts a new stream on w, keeping the level and buffers. It does not
// allocate.
func (z *Writer) Reset(w io.Writer) { z.w.Reset(w) }

// Write implements io.Writer.
func (z *Writer) Write(p []byte) (int, error) { return z.w.Write(p) }

// Flush writes out all input so far, so that a reader can decode it: the output
// ends with an empty stored block, on a byte boundary.
func (z *Writer) Flush() error { return z.w.Flush(false) }

// Close ends the stream. It does not close the underlying writer. Closing again
// does nothing.
func (z *Writer) Close() error { return z.w.Close() }

// Compress appends src, compressed as one stream, to dst. It does not allocate
// if dst has room for CompressBound(len(src)) bytes. It is safe for concurrent
// use. The output is that of a Writer.
func Compress(dst, src []byte, level int) ([]byte, error) {
	return deflate.Compress(deflate.Raw64, dst, src, level, deflate.EncodeOptions{}, nil)
}

// CompressBound returns the most bytes Compress appends for n bytes of input.
func CompressBound(n int) int { return deflate.Bound(deflate.Raw64, n) }
