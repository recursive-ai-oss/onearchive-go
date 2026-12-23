package deflate

import (
	"bytes"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
	"math"

	"recursiveai.org/go/onearchive/internal/core"
)

// Format is the wrapper around the Deflate data.
type Format uint8

// The formats. A unit is one raw stream, one zlib stream or one gzip member.
const (
	Raw   Format = iota // RFC 1951
	Zlib                // RFC 1950
	Gzip                // RFC 1952
	Raw64               // Deflate64 (APPNOTE 5.6): Deflate with a 64 KiB window
)

func (f Format) String() string { return [...]string{"deflate", "zlib", "gzip", "deflate64"}[f] }

// window is how far back a match may reach.
func (f Format) window() int {
	if f == Raw64 {
		return 2 * windowSize
	}
	return windowSize
}

// gzip header flags (RFC 1952 2.3.1).
const (
	FlagText    = 1 << 0
	FlagHCRC    = 1 << 1
	FlagExtra   = 1 << 2
	FlagName    = 1 << 3
	FlagComment = 1 << 4
)

// DefaultMaxHeaderField bounds a gzip name or comment.
const DefaultMaxHeaderField = 65535

// DecodeOptions configures a decoder.
type DecodeOptions struct {
	Limits         core.Limits
	Dict           []byte
	NoChecksum     bool
	Trailing       bool // bytes after the data are left alone
	SingleMember   bool // gzip: stop after each member
	MaxHeaderField int
}

// meter applies the size limit, and the ratio limit only if the caller set one:
// Deflate expands to about 1032 bytes per byte on its own.
func (o *DecodeOptions) meter(f Format) core.Meter {
	l := o.Limits
	if l.MaxExpansionRatio == 0 {
		l.MaxExpansionRatio = core.Unlimited
	}
	return core.NewMeter(l, f.String(), "")
}

// GzipHeader is a member header as stored.
type GzipHeader struct {
	Flags, XFL, OS       byte
	ModTime              uint32
	Extra, Name, Comment []byte
}

type stage uint8

const (
	stageStart   stage = iota // a unit header comes next
	stageBody                 // Deflate data
	stageTrailer              // the check values
	stageBetween              // after a unit
	stagePadding              // in the zero bytes after the last gzip member
	stageDone
)

// decoder decodes units: wrapper, Deflate data and check values.
type decoder struct {
	inflater
	formatID Format
	opt      DecodeOptions
	stage    stage
	meter    core.Meter
	header   GzipHeader
	sum      uint32
	size     uint32 // length of the unit's output, modulo 2^32
	hcrc     uint32
}

func (d *decoder) reset(f Format) {
	d.formatID, d.format, d.wide = f, f.String(), f == Raw64
	d.stage = stageStart
	d.meter = d.opt.meter(f)
	d.header = GzipHeader{}
	d.op, d.base, d.delivered, d.decodeErr = 0, 0, 0, nil
}

// step decodes into out until it returns stBlocked, stFull, stEnd (no more
// units to decode without being asked) or stError.
func (d *decoder) step() status {
	for {
		switch d.stage {
		case stageStart:
			if d.src != nil && d.op > d.delivered {
				return stBlocked
			}
			if s := d.start(); s != stOK {
				return s
			}
		case stageBody:
			from := d.op
			s := d.inflate()
			d.check(d.out[from:d.op])
			if s != stEnd {
				return s
			}
			d.Align()
			d.stage = stageTrailer
		case stageTrailer:
			if s := d.trailer(); s != stOK {
				return s
			}
			d.stage = stageBetween
		case stageBetween:
			if s := d.between(); s != stOK {
				return s
			}
		case stagePadding:
			return d.padding()
		default:
			return stEnd
		}
	}
}

func (d *decoder) check(p []byte) {
	d.size += uint32(len(p))
	if d.opt.NoChecksum {
		return
	}
	switch d.formatID {
	case Zlib:
		d.sum = updateAdler(d.sum, p)
	case Gzip:
		d.sum = crc32.Update(d.sum, crc32.IEEETable, p)
	}
}

// fill buffers n input bytes, n at most a few hundred.
func (d *decoder) fill(n int, expected string) status {
	for d.IEnd-d.IP < n {
		switch s := d.read(); s {
		case stOK:
		case stEnd:
			return d.short(expected)
		default:
			return s
		}
	}
	return stOK
}

// bytes consumes and returns the next n input bytes, which stay valid until the
// next read, and adds them to the header CRC.
func (d *decoder) bytes(n int, expected string) ([]byte, status) {
	if s := d.fill(n, expected); s != stOK {
		return nil, s
	}
	p := d.In[d.IP : d.IP+n]
	d.IP += n
	d.hcrc = crc32.Update(d.hcrc, crc32.IEEETable, p)
	return p, stOK
}

func (d *decoder) start() status {
	var dict []byte
	switch d.formatID {
	case Raw, Raw64:
		dict = d.opt.Dict
	case Zlib:
		// RFC 1950 2.2.
		h, s := d.bytes(2, "a zlib header")
		if s != stOK {
			return s
		}
		cmf, flg := h[0], h[1]
		if cmf&15 != 8 || cmf>>4 > 7 || (uint(cmf)<<8|uint(flg))%31 != 0 {
			return d.failBack(2, "a zlib header: method 8, window up to 32 KiB and a valid check")
		}
		if flg&0x20 != 0 {
			p, s := d.bytes(4, "a dictionary identifier")
			if s != stOK {
				return s
			}
			id := binary.BigEndian.Uint32(p)
			if d.opt.Dict == nil || adler32.Checksum(d.opt.Dict) != id {
				d.decodeErr = &core.DictionaryError{Format: d.format, ID: id}
				return stError
			}
			dict = d.opt.Dict
		}
	case Gzip:
		if s := d.gzipHeader(); s != stOK {
			return s
		}
	}
	d.resetStream()
	d.dict = dict[max(0, len(dict)-d.formatID.window()):]
	d.size, d.sum = 0, 0
	if d.formatID == Zlib {
		d.sum = 1
	}
	d.stage = stageBody
	return stOK
}

// gzipHeader reads a member header (RFC 1952 2.3).
func (d *decoder) gzipHeader() status {
	d.hcrc = 0
	h, s := d.bytes(10, "a gzip header")
	if s != stOK {
		return s
	}
	if h[0] != 0x1f || h[1] != 0x8b || h[2] != 8 {
		return d.failBack(len(h), "the gzip magic number and method 8")
	}
	if h[3]&0xE0 != 0 {
		return d.failBack(len(h)-3, "reserved flag bits to be zero")
	}
	g := GzipHeader{Flags: h[3], ModTime: binary.LittleEndian.Uint32(h[4:]), XFL: h[8], OS: h[9]}
	if g.Flags&FlagExtra != 0 {
		p, s := d.bytes(2, "an extra field length")
		if s != stOK {
			return s
		}
		n := int(binary.LittleEndian.Uint16(p))
		g.Extra = make([]byte, 0, min(n, 4096))
		for n > 0 {
			p, s := d.bytes(min(n, 512), "an extra field")
			if s != stOK {
				return s
			}
			g.Extra = append(g.Extra, p...)
			n -= len(p)
		}
	}
	if g.Flags&FlagName != 0 {
		if g.Name, s = d.text("a file name ending in zero"); s != stOK {
			return s
		}
	}
	if g.Flags&FlagComment != 0 {
		if g.Comment, s = d.text("a comment ending in zero"); s != stOK {
			return s
		}
	}
	if g.Flags&FlagHCRC != 0 {
		want := uint16(d.hcrc)
		p, s := d.bytes(2, "a header CRC")
		if s != stOK {
			return s
		}
		if !d.opt.NoChecksum && binary.LittleEndian.Uint16(p) != want {
			d.decodeErr = &core.ChecksumError{Format: d.format, Offset: d.offset() - 2, Checksum: "header CRC"}
			return stError
		}
	}
	d.header = g
	return stOK
}

// text reads a zero-terminated header field, without the zero.
func (d *decoder) text(expected string) ([]byte, status) {
	limit := core.Resolve(int64(d.opt.MaxHeaderField), DefaultMaxHeaderField)
	out := []byte{}
	for {
		if s := d.fill(1, expected); s != stOK {
			return nil, s
		}
		n := bytes.IndexByte(d.In[d.IP:d.IEnd], 0)
		more := n < 0
		if more {
			n = d.IEnd - d.IP
		}
		if total := int64(len(out)) + int64(n); total > limit && limit != math.MaxInt64 {
			d.decodeErr = &core.LimitError{Format: d.format, Limit: "MaxHeaderField", Max: limit, Value: total}
			return nil, stError
		}
		if !more {
			p, _ := d.bytes(n+1, expected)
			return append(out, p[:n]...), stOK
		}
		p, _ := d.bytes(n, expected)
		out = append(out, p...)
	}
}

func (d *decoder) trailer() status {
	n := 0
	switch d.formatID {
	case Zlib:
		n = 4
	case Gzip:
		n = 8
	}
	p, s := d.bytes(n, "the check values")
	if s != stOK {
		return s
	}
	if d.opt.NoChecksum {
		return stOK
	}
	switch d.formatID {
	case Zlib:
		if binary.BigEndian.Uint32(p) != d.sum {
			d.decodeErr = &core.ChecksumError{Format: d.format, Offset: d.offset() - 4, Checksum: "Adler-32"}
			return stError
		}
	case Gzip:
		if binary.LittleEndian.Uint32(p) != d.sum {
			d.decodeErr = &core.ChecksumError{Format: d.format, Offset: d.offset() - 8, Checksum: "CRC-32"}
			return stError
		}
		if binary.LittleEndian.Uint32(p[4:]) != d.size {
			return d.fail("the length of the member's content")
		}
	}
	return stOK
}

// between decides what follows a unit: another gzip member, the end, or, unless
// trailing bytes are allowed, an error.
func (d *decoder) between() status {
	if d.formatID == Gzip && d.opt.SingleMember || d.formatID != Gzip && d.opt.Trailing {
		return stEnd
	}
	for d.IEnd-d.IP < 2 {
		s := d.read()
		if s == stEnd {
			break
		}
		if s != stOK {
			return s
		}
		if d.formatID != Gzip || d.In[d.IP] != 0x1f {
			break
		}
	}
	rest := d.In[d.IP:d.IEnd]
	switch {
	case len(rest) == 0:
	case d.formatID == Gzip && len(rest) >= 2 && rest[0] == 0x1f && rest[1] == 0x8b:
		d.stage = stageStart
		return stOK
	case d.zeroNext():
		d.stage = stagePadding
		return d.padding()
	case !d.opt.Trailing:
		return d.fail("the end of the input")
	}
	d.stage = stageDone
	return stEnd
}

// zeroNext reports whether what follows a gzip member begins as padding. With
// trailing bytes allowed there is nothing to check, and they are left alone.
func (d *decoder) zeroNext() bool {
	return d.formatID == Gzip && !d.opt.Trailing && d.IP < d.IEnd && d.In[d.IP] == 0
}

// padding reads the zero bytes that may end gzip input, as tape and block
// devices leave them: nothing else may follow, not even another member.
func (d *decoder) padding() status {
	for {
		for d.IP < d.IEnd {
			if d.In[d.IP] != 0 {
				return d.fail("the end of the input")
			}
			d.IP++
		}
		switch s := d.read(); s {
		case stOK:
		case stEnd:
			d.stage = stageDone
			return stEnd
		default:
			return s
		}
	}
}

func updateAdler(sum uint32, p []byte) uint32 {
	// RFC 1950 9. hash/adler32 cannot continue from a value.
	const mod = 65521
	s1, s2 := sum&0xffff, sum>>16
	for len(p) > 0 {
		// 5552 is the most bytes s2 can take without overflowing.
		q := p[:min(len(p), 5552)]
		p = p[len(q):]
		for len(q) >= 8 {
			v := (*[8]byte)(q)
			for _, c := range v {
				s1 += uint32(c)
				s2 += s1
			}
			q = q[8:]
		}
		for _, c := range q {
			s1 += uint32(c)
			s2 += s1
		}
		s1 %= mod
		s2 %= mod
	}
	return s2<<16 | s1
}
