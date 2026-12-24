package cab

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
)

// Method is the compression of a folder.
type Method uint8

// The methods of [MS-CAB] 2.2. Quantum is listed but cannot be decoded.
const (
	Stored  Method = 0
	MSZIP   Method = 1
	Quantum Method = 2
	LZX     Method = 3
)

// String returns the method's name, or its number if it has none here.
func (m Method) String() string {
	switch m {
	case Stored:
		return "stored"
	case MSZIP:
		return "mszip"
	case Quantum:
		return "quantum"
	case LZX:
		return "lzx"
	}
	return "method " + strconv.Itoa(int(m))
}

// Folder is one record of the folder table: a run of data blocks that are
// decompressed as one stream.
type Folder struct {
	Method       Method
	TypeCompress uint16 // as stored; the method is its low four bits
	WindowBits   int    // base-2 logarithm of the LZX window; 0 otherwise
	DataOffset   int64  // of the first data block
	Blocks       int    // data blocks in this cabinet
	Reserve      []byte // the application's area in the record
}

// Attributes are a file's attribute bits ([MS-CAB] 2.3).
type Attributes uint16

// The attribute bits.
const (
	AttrReadOnly Attributes = 0x01
	AttrHidden   Attributes = 0x02
	AttrSystem   Attributes = 0x04
	AttrArchive  Attributes = 0x20
	AttrExecute  Attributes = 0x40 // run after extraction
	AttrUTF8     Attributes = 0x80 // the name is UTF-8
)

// Continuation says whether a file's data lies partly in other cabinets.
type Continuation uint8

// The kinds of continuation.
const (
	NotContinued Continuation = iota
	FromPrevious
	ToNext
	FromPreviousToNext
)

// Entry is one file of a cabinet. It must not be changed.
type Entry struct {
	// Name is the decoded name with '\' turned into '/'. It is not sanitised.
	Name    string
	RawName []byte // the stored bytes, without the terminating zero

	Size         int64
	FolderOffset int64 // of the file's first byte in its folder's content

	// Folder indexes Reader.Folders. RawFolder is the stored value, which for
	// a continued file is a marker instead.
	Folder       int
	RawFolder    uint16
	Continuation Continuation

	Attributes Attributes
	// Date and Time are the stored MS-DOS values. Modified reads them as UTC,
	// and is zero if they are not a time.
	Date, Time uint16
	Modified   time.Time

	r *Reader
}

// Method returns the compression of the entry's folder.
func (e *Entry) Method() Method { return e.r.folders[e.Folder].Method }

// Mode returns permissions from the attributes: 0444, plus 0200 unless the file
// is read-only and 0111 if it is marked to be run. Hidden and system show only
// in Attributes. A cabinet has no directories or links.
func (e *Entry) Mode() fs.FileMode {
	mode := fs.FileMode(0o444)
	if e.Attributes&AttrReadOnly == 0 {
		mode |= 0o200
	}
	if e.Attributes&AttrExecute != 0 {
		mode |= 0o111
	}
	return mode
}

// Open returns the file's content. Errors in the data are reported by Read,
// after the bytes before them. Close the result to let the next file continue
// from here. Close may be called while a Read is running: it does not wait, and
// that Read may still give data or an error. A second Close does nothing and
// returns nil, and a Read after Close returns an error matching fs.ErrClosed.
func (e *Entry) Open() (io.ReadCloser, error) {
	return e.OpenContext(context.Background())
}

// OpenContext is Open; reads stop with ctx's error when ctx is done.
func (e *Entry) OpenContext(ctx context.Context) (io.ReadCloser, error) {
	if err := e.check(ctx); err != nil {
		return nil, err
	}
	return &content{ctx: ctx, e: e}, nil
}

// Append appends the file's content to dst and returns the extended slice. On
// error it returns dst as it was passed.
func (e *Entry) Append(dst []byte) ([]byte, error) {
	return e.AppendContext(context.Background(), dst)
}

// AppendContext is Append, stopping with ctx's error when ctx is done.
func (e *Entry) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	if err := e.check(ctx); err != nil {
		return dst, err
	}
	c := content{ctx: ctx, e: e}
	defer c.release()
	// The size is a claim until the data is there, so it is not believed far.
	out := slices.Grow(dst, int(min(e.Size, 1<<20)))
	for c.read < e.Size {
		p, err := c.chunk()
		if err != nil {
			return dst, err
		}
		out = append(out, p...)
		c.read += int64(len(p))
	}
	return out, nil
}

// check refuses what cannot be read.
func (e *Entry) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unsupported := func(feature string) error {
		return &UnsupportedError{Format: formatName, Entry: e.Name, Feature: feature}
	}
	h := &e.r.header
	switch e.Continuation {
	case FromPrevious, FromPreviousToNext:
		return unsupported("file continued from cabinet " + strconv.Quote(h.PreviousCabinet))
	case ToNext:
		return unsupported("file continued in cabinet " + strconv.Quote(h.NextCabinet))
	}
	return e.r.checkFolder(e.Name, &e.r.folders[e.Folder])
}

// content reads one file. It holds a decoder from its first read until it is
// closed or finished.
type content struct {
	ctx   context.Context
	e     *Entry
	d     *decoder
	read  int64
	err   error
	guard core.Guard
}

// chunk returns the next bytes of the file that are decoded, decoding a block
// if none are.
func (c *content) chunk() ([]byte, error) {
	if err := c.e.r.damaged(c.e); err != nil {
		c.release()
		return nil, err
	}
	at := c.e.FolderOffset + c.read
	if c.d == nil {
		c.d = c.e.r.take(c.e.Folder, at)
	}
	p, err := c.d.at(c.ctx, at, c.e.Name)
	if err != nil {
		c.d = nil // its state is not to be trusted
		return nil, err
	}
	return p[:min(int64(len(p)), c.e.Size-c.read)], nil
}

func (c *content) release() {
	if c.d != nil {
		c.e.r.put(c.d)
		c.d = nil
	}
}

// Read implements io.Reader.
func (c *content) Read(p []byte) (int, error) {
	if err := c.guard.Enter(fs.ErrClosed); err != nil {
		return 0, err
	}
	n, err := c.next(p)
	if c.guard.Leave() {
		c.release()
		c.guard.Released()
	}
	return n, err
}

func (c *content) next(p []byte) (int, error) {
	switch {
	case c.err != nil:
		return 0, c.err
	case c.read >= c.e.Size:
		c.release()
		return 0, io.EOF
	}
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	b, err := c.chunk()
	if err != nil {
		c.err = err
		return 0, err
	}
	n := copy(p, b)
	c.read += int64(n)
	return n, nil
}

// Close implements io.Closer. It keeps the decoder for a later file, or leaves
// that to a Read that is running.
func (c *content) Close() error {
	if c.guard.Close() {
		c.release()
		c.guard.Released()
	}
	return nil
}

// String returns the name of the value: "none", "from previous", "to next" or "from previous to next",
// or "unknown" for a value that is none of the constants.
func (c Continuation) String() string {
	names := [...]string{"none", "from previous", "to next", "from previous to next"}
	if int(c) < len(names) {
		return names[c]
	}
	return "unknown"
}
