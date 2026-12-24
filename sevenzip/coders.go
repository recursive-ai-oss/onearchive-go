package sevenzip

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"

	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/zstd"
)

// pipeline is the chain of coders that decodes one folder.
type pipeline struct {
	ctx      context.Context // of the call that builds the chain
	r        *Reader
	f        *Folder
	entry    string // the entry being read, for errors
	offsets  []int64
	sizes    []int64
	consumed int64 // bytes read from the packed streams
	window   int64 // what each Zstandard coder may use
	// models are the decoders that hold model memory until they are closed.
	models []io.Closer
}

// close gives back the memory of a chain that will not be read further.
func (p *pipeline) close() {
	for _, m := range p.models {
		_ = m.Close() // what went wrong has been reported by Read
	}
}

// packed reads one packed stream and counts.
type packed struct {
	p *pipeline
	r *io.SectionReader
}

func (s *packed) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	s.p.consumed += int64(n)
	return n, err
}

// stage is one coder's output, cut to the size the header gives it.
type stage struct {
	p      *pipeline
	method Method
	r      io.Reader
	left   int64
}

func (s *stage) Read(b []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > s.left {
		b = b[:s.left]
	}
	n, err := s.r.Read(b)
	s.left -= int64(n)
	if err == io.EOF {
		if s.left > 0 {
			err = &FormatError{Format: formatName, Entry: s.p.entry, Offset: s.p.offset(),
				Expected: "as much " + s.method.String() + " data as the header declares", Err: io.ErrUnexpectedEOF}
		} else {
			err = nil
		}
	}
	if err != nil {
		err = s.p.wrap(s.method, err)
	}
	return n, err
}

func (p *pipeline) offset() int64 {
	if len(p.offsets) == 0 {
		return -1
	}
	return p.offsets[0]
}

// wrap places a codec's error in the archive.
func (p *pipeline) wrap(m Method, err error) error {
	var fe *FormatError
	if !errors.Is(err, ErrFormat) || errors.As(err, &fe) && fe.Format == formatName {
		return err
	}
	return &FormatError{Format: formatName, Entry: p.entry, Offset: p.offset(), Expected: "valid " + m.String() + " data", Err: err}
}

// metered applies the expansion ratio to the folder's content.
type metered struct {
	p     *pipeline
	r     io.Reader
	meter core.Meter
}

func (m *metered) Read(b []byte) (int, error) {
	n, err := m.r.Read(b)
	if merr := m.meter.Add(n, m.p.consumed); merr != nil {
		return 0, merr
	}
	return n, err
}

var branchArch = map[Method]filter.Arch{
	0x04: filter.X86, BCJX86: filter.X86,
	0x05: filter.PowerPC, BCJPowerPC: filter.PowerPC,
	0x06: filter.IA64, BCJIA64: filter.IA64,
	0x07: filter.ARM, BCJARM: filter.ARM,
	0x08: filter.ARMThumb, BCJARMThumb: filter.ARMThumb,
	0x09: filter.SPARC, BCJSPARC: filter.SPARC,
	BCJARM64: filter.ARM64,
	BCJRISCV: filter.RISCV,
}

// newDecoder checks a folder's coders, their properties and what they would
// allocate, and only then builds the chain.
func (r *Reader) newDecoder(ctx context.Context, f *Folder, offsets, sizes []int64, entry string) (*decoder, error) {
	p := &pipeline{ctx: ctx, r: r, f: f, entry: entry, offsets: offsets, sizes: sizes}
	var dictionaries, memory uint64
	zstds := int64(0)
	encrypted := false
	for _, c := range f.Coders {
		bad := func(what string) error {
			return formatError(-1, entry, what+" of the "+c.Method.String()+" coder")
		}
		if c.NumIn != 1 || c.NumOut != 1 {
			return nil, unsupported(entry, "coder "+c.Method.String()+" with several streams")
		}
		switch c.Method {
		case Copy, Deflate, Deflate64, BZip2:
		case Delta:
			if len(c.Properties) != 1 {
				return nil, bad("a property byte")
			}
		case LZMA:
			props, err := lzma.ParseProperties(c.Properties)
			if err != nil {
				return nil, bad("valid properties")
			}
			dictionaries += uint64(props.DictionarySize)
		case LZMA2:
			if len(c.Properties) != 1 {
				return nil, bad("a property byte")
			}
			size, err := lzma.DictionarySize(c.Properties[0])
			if err != nil {
				return nil, bad("a dictionary size code of at most 40")
			}
			dictionaries += uint64(size)
		case PPMd:
			props, err := ppmd.ParseProperties(c.Properties)
			if err != nil {
				return nil, bad("valid properties")
			}
			memory += uint64(props.Memory)
		case Zstd, zstandardShort:
			zstds++
		case AES:
			if _, ok := parseAESProps(c.Properties); !ok {
				return nil, bad("valid properties")
			}
			encrypted = true
		default:
			if _, ok := branchArch[c.Method]; !ok {
				return nil, unsupported(entry, "coder "+c.Method.String())
			}
			if n := len(c.Properties); n != 0 && n != 4 {
				return nil, bad("no properties, or a start offset,")
			}
		}
	}
	if encrypted && r.cfg.password == "" {
		return nil, &PasswordError{Format: formatName, Entry: entry}
	}
	l := r.cfg.limits
	if err := core.CheckWindow(l, formatName, dictionaries, DefaultMaxWindowSize); err != nil {
		return nil, err
	}
	if err := core.CheckMemory(l, formatName, memory, DefaultMaxMemory); err != nil {
		return nil, err
	}
	p.window = Unlimited
	if max := core.Resolve(l.MaxWindowSize, DefaultMaxWindowSize); zstds > 0 && max != math.MaxInt64 {
		if p.window = (max - int64(dictionaries)) / zstds; p.window <= 0 {
			return nil, &LimitError{Format: formatName, Entry: entry, Limit: "MaxWindowSize", Max: max, Value: int64(dictionaries) + 1}
		}
	}

	out, err := p.output(f.MainOutStream)
	if err != nil {
		return nil, err
	}
	ml := l
	ml.MaxTotalSize, ml.MaxEntrySize = Unlimited, Unlimited // checked on the declared sizes
	return &decoder{out: &metered{p: p, r: out, meter: core.NewMeter(ml, formatName, "")}, pipe: p}, nil
}

// decodable reports whether this package can run the coder.
func (c Coder) decodable() bool {
	if c.NumIn != 1 || c.NumOut != 1 {
		return false
	}
	switch c.Method {
	case Copy, Delta, AES:
		return true
	}
	_, branch := branchArch[c.Method]
	return branch || c.Method.decompresses()
}

// decompresses reports whether m is a compression method, not a filter or a
// cipher.
func (m Method) decompresses() bool {
	switch m {
	case LZMA, LZMA2, Deflate, Deflate64, BZip2, PPMd, Zstd, zstandardShort:
		return true
	}
	return false
}

// output builds the chain that produces output stream out. The graph is a tree
// of at most 64 coders, so the recursion is bounded.
func (p *pipeline) output(out int) (io.Reader, error) {
	// Every coder has one output here, so stream numbers are coder numbers for
	// outputs and, inputs being one per coder, for inputs too.
	c := &p.f.Coders[out]
	var in io.Reader
	for _, b := range p.f.BindPairs {
		if b.In == out {
			var err error
			if in, err = p.output(b.Out); err != nil {
				return nil, err
			}
		}
	}
	if in == nil {
		for i, s := range p.f.PackedStreams {
			if s == out {
				in = &packed{p: p, r: io.NewSectionReader(p.r.src.R, p.offsets[i], p.sizes[i])}
			}
		}
	}
	size := p.f.UnpackSizes[out]
	r, err := p.coder(c, in, size)
	if err != nil {
		return nil, p.wrap(c.Method, err)
	}
	return &stage{p: p, method: c.Method, r: r, left: size}, nil
}

func (p *pipeline) coder(c *Coder, in io.Reader, size int64) (io.Reader, error) {
	// The sizes and what the coders allocate have been checked already.
	unbounded := Limits{MaxTotalSize: Unlimited, MaxEntrySize: Unlimited, MaxExpansionRatio: Unlimited,
		MaxWindowSize: Unlimited, MaxMemory: Unlimited}
	switch c.Method {
	case Copy:
		return in, nil
	case Deflate:
		return flate.NewReader(in, flate.WithLimits(unbounded)), nil
	case Deflate64:
		return deflate64.NewReader(in, deflate64.WithLimits(unbounded)), nil
	case BZip2:
		return bzip2.NewReader(in, bzip2.WithLimits(unbounded)), nil
	case LZMA:
		props, err := lzma.ParseProperties(c.Properties)
		if err != nil {
			return nil, err
		}
		return lzma.NewRawReader(in, props, size, lzma.WithLimits(unbounded))
	case LZMA2:
		return lzma.NewLZMA2Reader(in, c.Properties[0], lzma.WithLimits(unbounded))
	case PPMd:
		props, err := ppmd.ParseProperties(c.Properties)
		if err != nil {
			return nil, err
		}
		z, err := ppmd.NewReader(in, props, size, ppmd.WithLimits(unbounded))
		if err != nil {
			return nil, err
		}
		p.models = append(p.models, z)
		return z, nil
	case Zstd, zstandardShort:
		l := unbounded
		l.MaxWindowSize = p.window
		return zstd.NewReader(in, zstd.WithLimits(l)), nil
	case AES:
		props, _ := parseAESProps(c.Properties)
		key, err := p.r.key(p.ctx, props)
		if err != nil {
			return nil, err
		}
		return newDecrypter(in, key, props.iv)
	case Delta:
		d, err := filter.NewDeltaDecoder(int(c.Properties[0]) + 1)
		if err != nil {
			return nil, err
		}
		return filter.NewReader(in, d), nil
	}
	var start uint32
	if len(c.Properties) == 4 {
		start = binary.LittleEndian.Uint32(c.Properties)
	}
	b, err := filter.NewDecoder(branchArch[c.Method], start)
	if err != nil {
		return nil, formatError(-1, p.entry, "an aligned start offset of the "+c.Method.String()+" coder")
	}
	return filter.NewReader(in, b), nil
}
