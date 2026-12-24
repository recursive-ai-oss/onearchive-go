package sevenzip

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
	"unicode/utf16"

	"recursiveai.org/go/onearchive/internal/core"
)

// parser reads header records from memory. The first failure sticks: what is
// read after it is zero.
type parser struct {
	b    []byte
	pos  int
	base int64 // offset of b in the archive, or -1 if b was decoded
	cfg  *readerConfig
	err  error
}

func (p *parser) fail(err error) {
	if p.err == nil {
		p.err = err
		p.pos = len(p.b)
	}
}

func (p *parser) offset() int64 {
	if p.base < 0 {
		return -1
	}
	return p.base + int64(p.pos)
}

func (p *parser) invalid(expected string) { p.fail(formatError(p.offset(), "", expected)) }

func (p *parser) left() int { return len(p.b) - p.pos }

func (p *parser) byte() byte {
	if p.pos >= len(p.b) {
		p.invalid("more header data")
		return 0
	}
	c := p.b[p.pos]
	p.pos++
	return c
}

func (p *parser) bytes(n uint64) []byte {
	if n > uint64(p.left()) {
		p.invalid("a length within the header")
		return nil
	}
	s := p.b[p.pos : p.pos+int(n)]
	p.pos += int(n)
	return s
}

func (p *parser) uint32() uint32 {
	s := p.bytes(4)
	if s == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(s)
}

func (p *parser) uint64() uint64 {
	s := p.bytes(8)
	if s == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(s)
}

// number reads the variable-length UINT64: the high bits of the first byte say
// how many bytes follow, little-endian, and its other bits are the top ones.
func (p *parser) number() uint64 {
	first := p.byte()
	var v uint64
	mask := byte(0x80)
	for i := 0; i < 8; i++ {
		if first&mask == 0 {
			return v | uint64(first&(mask-1))<<(8*i)
		}
		v |= uint64(p.byte()) << (8 * i)
		mask >>= 1
	}
	return v
}

// size reads a number that is a length, which must fit an int64.
func (p *parser) size() int64 {
	v := p.number()
	if v > math.MaxInt64 {
		p.invalid("a size below 2^63")
		return 0
	}
	return int64(v)
}

// count reads how many items follow, each at least a byte long.
func (p *parser) count() int {
	v := p.number()
	if v > uint64(p.left()) {
		p.invalid("a count within the header")
		return 0
	}
	return int(v)
}

func (p *parser) expect(id uint64, what string) {
	if p.number() != id {
		p.invalid(what)
	}
}

// bitVector reads n bits, the first in the high bit of the first byte.
func (p *parser) bitVector(n int) []bool {
	s := p.bytes(uint64(n+7) / 8)
	if s == nil {
		return nil
	}
	v := make([]bool, n)
	for i := range v {
		v[i] = s[i/8]&(0x80>>(i%8)) != 0
	}
	return v
}

// defined reads the "all are defined" byte and, if it is zero, the bit vector.
func (p *parser) defined(n int) []bool {
	if p.byte() == 0 {
		return p.bitVector(n)
	}
	v := make([]bool, n)
	for i := range v {
		v[i] = true
	}
	return v
}

// digests reads n optional CRCs.
func (p *parser) digests(n int) []*uint32 {
	def := p.defined(n)
	v := make([]*uint32, len(def))
	for i, d := range def {
		if d {
			c := p.uint32()
			v[i] = &c
		}
	}
	return v
}

// streams is a StreamsInfo record.
type streams struct {
	packPos   int64 // from the end of the signature header
	packSizes []int64
	folders   []Folder
}

// entryCount applies MaxEntries to a count of files, folders or streams before
// anything of that size is allocated.
func (p *parser) entryCount(n uint64) bool {
	if err := core.CheckEntries(p.cfg.limits, formatName, n); err != nil {
		p.fail(err)
		return false
	}
	return true
}

func (p *parser) streamsInfo() *streams {
	s := &streams{}
	id := p.number()
	if id == idPackInfo {
		p.packInfo(s)
		id = p.number()
	}
	if id == idUnpackInfo {
		p.unpackInfo(s)
		id = p.number()
	}
	sub := false
	if id == idSubStreamsInfo {
		sub = true
		p.subStreamsInfo(s)
		id = p.number()
	}
	if id != idEnd {
		p.invalid("the end of the streams information")
	}
	if p.err != nil {
		return s
	}
	// Without substreams information every folder is one stream.
	next := 0
	for i := range s.folders {
		f := &s.folders[i]
		if !sub {
			f.Sizes = []int64{f.UnpackSize}
			f.CRCs = []*uint32{nil}
			if f.HasCRC {
				c := f.CRC
				f.CRCs[0] = &c
			}
		}
		f.FirstPackStream = next
		next += len(f.PackedStreams)
	}
	if next != len(s.packSizes) {
		p.invalid("as many packed streams as the folders read")
	}
	return s
}

func (p *parser) packInfo(s *streams) {
	s.packPos = p.size()
	n := p.count()
	// A folder reads at most a few packed streams.
	if !p.entryCount(uint64(n) / 4) {
		return
	}
	id := p.number()
	if id == idSize {
		s.packSizes = make([]int64, n)
		total := s.packPos
		for i := range s.packSizes {
			v := p.size()
			if v > math.MaxInt64-total {
				p.invalid("packed sizes below 2^63 together")
				return
			}
			total += v
			s.packSizes[i] = v
		}
		id = p.number()
	} else if n != 0 {
		p.invalid("the sizes of the packed streams")
	}
	if id == idCRC {
		// The CRCs of packed streams are not needed: the content has its own.
		p.digests(n)
		id = p.number()
	}
	if id != idEnd {
		p.invalid("the end of the pack information")
	}
}

func (p *parser) unpackInfo(s *streams) {
	p.expect(idFolder, "the folders")
	n := p.count()
	if !p.entryCount(uint64(n)) {
		return
	}
	if p.byte() != 0 {
		p.fail(unsupported("", "folders stored in an additional stream"))
		return
	}
	s.folders = make([]Folder, 0, min(n, 1024))
	// A small compressed header can declare very many folders. Each is read
	// into scratch, and those with the same record share one copy of its
	// coders, bind pairs and packed streams.
	var scratch Folder
	first := map[string]int{} // folder index by record
	for i := range n {
		start := p.pos
		p.folder(&scratch)
		if p.err != nil {
			return
		}
		f := scratch
		record := p.b[start:p.pos]
		if k, ok := first[string(record)]; ok {
			g := &s.folders[k]
			f.Coders, f.BindPairs, f.PackedStreams = g.Coders, g.BindPairs, g.PackedStreams
		} else {
			first[string(record)] = i
			f.Coders = append([]Coder{}, f.Coders...)
			for k := range f.Coders {
				f.Coders[k].Properties = bytes.Clone(f.Coders[k].Properties)
			}
			f.BindPairs = append([]BindPair{}, f.BindPairs...)
			f.PackedStreams = append([]int{}, f.PackedStreams...)
		}
		s.folders = append(s.folders, f)
	}
	p.expect(idCodersUnpackSize, "the unpack sizes")
	for i := range s.folders {
		f := &s.folders[i]
		for j := range f.UnpackSizes {
			f.UnpackSizes[j] = p.size()
		}
		f.UnpackSize = f.UnpackSizes[f.MainOutStream]
	}
	id := p.number()
	if id == idCRC {
		for i, c := range p.digests(n) {
			if c != nil {
				s.folders[i].CRC, s.folders[i].HasCRC = *c, true
			}
		}
		id = p.number()
	}
	if id != idEnd {
		p.invalid("the end of the unpack information")
	}
}

// folder reads one folder and checks that its coders form a tree from the
// packed streams to one output. It reuses the storage of f's Coders, BindPairs
// and PackedStreams, and leaves Properties pointing into the header.
func (p *parser) folder(f *Folder) {
	n := p.number()
	if n == 0 {
		p.invalid("at least one coder in a folder")
		return
	}
	if limit := core.Resolve(int64(p.cfg.maxCoders), DefaultMaxCodersPerFolder); n > uint64(limit) {
		p.fail(&LimitError{Format: formatName, Limit: "MaxCodersPerFolder", Max: limit, Value: core.Clamp(n)})
		return
	}
	if n > maxStreams {
		p.invalid("at most 64 coders in a folder")
		return
	}
	f.Coders = slices.Grow(f.Coders[:0], int(n))[:n]
	clear(f.Coders)
	numIn, numOut := 0, 0
	for i := range f.Coders {
		c := &f.Coders[i]
		flags := p.byte()
		if flags&0xC0 != 0 {
			p.invalid("coder flags without the reserved bits")
			return
		}
		id := p.bytes(uint64(flags & 0x0F))
		if len(id) > 8 {
			p.invalid("a method ID of at most 8 bytes")
			return
		}
		for _, b := range id {
			c.Method = c.Method<<8 | Method(b)
		}
		c.NumIn, c.NumOut = 1, 1
		if flags&0x10 != 0 {
			in, out := p.number(), p.number()
			if in > maxStreams || out > maxStreams {
				p.invalid("at most 64 streams of a coder")
				return
			}
			c.NumIn, c.NumOut = int(in), int(out)
		}
		if flags&0x20 != 0 {
			c.Properties = p.bytes(p.number())
		}
		numIn += c.NumIn
		numOut += c.NumOut
	}
	if numIn > maxStreams || numOut > maxStreams || numOut == 0 || numIn < numOut {
		p.invalid("between 1 and 64 streams in a folder, no more out than in")
		return
	}
	var boundIn, boundOut uint64
	f.BindPairs = slices.Grow(f.BindPairs[:0], numOut-1)[:numOut-1]
	for i := range f.BindPairs {
		in, out := p.number(), p.number()
		if in >= uint64(numIn) || out >= uint64(numOut) || boundIn&(1<<in) != 0 || boundOut&(1<<out) != 0 {
			p.invalid("bind pairs that use each stream once")
			return
		}
		boundIn |= 1 << in
		boundOut |= 1 << out
		f.BindPairs[i] = BindPair{int(in), int(out)}
	}
	packed := numIn - len(f.BindPairs)
	f.PackedStreams = slices.Grow(f.PackedStreams[:0], packed)[:packed]
	if packed == 1 {
		f.PackedStreams[0] = bits.TrailingZeros64(^boundIn)
	} else {
		for i := range f.PackedStreams {
			in := p.number()
			if in >= uint64(numIn) || boundIn&(1<<in) != 0 {
				p.invalid("packed stream indexes that use each stream once")
				return
			}
			boundIn |= 1 << in
			f.PackedStreams[i] = int(in)
		}
	}
	f.MainOutStream = bits.TrailingZeros64(^boundOut)
	f.UnpackSizes = make([]int64, numOut)
	if p.err == nil && !acyclic(f) {
		p.invalid("a coder graph in which every coder leads to the output")
	}
}

// acyclic walks back from the main output: every coder must be reached exactly
// once, which rules out loops and coders that lead nowhere.
func acyclic(f *Folder) bool {
	var outCoder, inStart [maxStreams]int
	in, out := 0, 0
	for i, c := range f.Coders {
		inStart[i] = in
		in += c.NumIn
		for range c.NumOut {
			outCoder[out] = i
			out++
		}
	}
	var seen uint64
	todo := []int{outCoder[f.MainOutStream]}
	visited := 0
	for len(todo) > 0 {
		i := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen&(1<<i) != 0 {
			return false
		}
		seen |= 1 << i
		visited++
		for k := inStart[i]; k < inStart[i]+f.Coders[i].NumIn; k++ {
			for _, b := range f.BindPairs {
				if b.In == k {
					todo = append(todo, outCoder[b.Out])
				}
			}
		}
	}
	return visited == len(f.Coders)
}

func (p *parser) subStreamsInfo(s *streams) {
	num := make([]int, len(s.folders))
	for i := range num {
		num[i] = 1
	}
	id := p.number()
	if id == idNumUnpackStream {
		total := uint64(0)
		for i := range num {
			v := p.number()
			if v > math.MaxInt32 {
				p.invalid("a plausible number of files in a folder")
				return
			}
			total += v
			if !p.entryCount(total) {
				return
			}
			num[i] = int(v)
		}
		id = p.number()
	}
	// Every file but the last of its folder has a size stored.
	stored := uint64(0)
	for _, n := range num {
		stored += uint64(max(n-1, 0))
	}
	if stored > uint64(p.left()) {
		p.invalid("a size for every file of a folder but the last")
		return
	}
	hasSizes := id == idSize
	for i := range s.folders {
		f := &s.folders[i]
		if num[i] == 0 {
			continue
		}
		if num[i] > 1 && !hasSizes {
			p.invalid("the sizes of the files of a folder")
			return
		}
		f.Sizes = make([]int64, num[i])
		rest := f.UnpackSize
		for k := range num[i] - 1 {
			v := p.size()
			if v > rest {
				p.invalid("file sizes within the folder's size")
				return
			}
			rest -= v
			f.Sizes[k] = v
		}
		f.Sizes[num[i]-1] = rest
	}
	if hasSizes {
		id = p.number()
	}
	// A folder with one file and a CRC of its own has none stored here.
	unknown := 0
	for i := range s.folders {
		if num[i] != 1 || !s.folders[i].HasCRC {
			unknown += num[i]
		}
	}
	var sums []*uint32
	if id == idCRC {
		sums = p.digests(unknown)
		id = p.number()
	}
	if p.err != nil {
		return
	}
	for i := range s.folders {
		f := &s.folders[i]
		f.CRCs = make([]*uint32, num[i])
		if num[i] == 1 && f.HasCRC {
			c := f.CRC
			f.CRCs[0] = &c
		} else if len(sums) >= num[i] {
			copy(f.CRCs, sums)
			sums = sums[num[i]:]
		}
	}
	if id != idEnd {
		p.invalid("the end of the substreams information")
	}
}

// file is one record of FilesInfo.
type file struct {
	raw                        []byte
	mtime, atime, ctime        *uint64
	attr                       *uint32
	emptyStream, emptyFile, an bool
}

// filesInfo reads the file list; substreams is the number of files with
// content the folders provide.
func (p *parser) filesInfo(substreams int) []file {
	n := p.number()
	if !p.entryCount(n) {
		return nil
	}
	// A file has content in a folder or a bit in the empty-stream vector.
	if n > uint64(substreams)+8*uint64(p.left()) {
		p.invalid("a number of files the header can describe")
		return nil
	}
	files := make([]file, n)
	var seen uint32
	var empty []int // the files without a stream
	for p.err == nil {
		kind := p.number()
		if kind == idEnd {
			break
		}
		body := p.bytes(p.number())
		if p.err != nil {
			break
		}
		if kind < 32 && kind != idDummy {
			if seen&(1<<kind) != 0 {
				p.invalid("each file property once")
				break
			}
			seen |= 1 << kind
		}
		q := parser{b: body, base: -1, cfg: p.cfg}
		if p.base >= 0 {
			q.base = p.offset() - int64(len(body))
		}
		switch kind {
		case idEmptyStream:
			for i, v := range q.bitVector(len(files)) {
				files[i].emptyStream = v
				if v {
					empty = append(empty, i)
				}
			}
		case idEmptyFile:
			for i, v := range q.bitVector(len(empty)) {
				files[empty[i]].emptyFile = v
			}
		case idAnti:
			for i, v := range q.bitVector(len(empty)) {
				files[empty[i]].an = v
			}
		case idName:
			q.names(files)
		case idCTime, idATime, idMTime:
			def := q.defined(len(files))
			q.external()
			for i, d := range def {
				if !d {
					continue
				}
				v := q.uint64()
				switch kind {
				case idCTime:
					files[i].ctime = &v
				case idATime:
					files[i].atime = &v
				default:
					files[i].mtime = &v
				}
			}
		case idWinAttributes:
			def := q.defined(len(files))
			q.external()
			for i, d := range def {
				if d {
					v := q.uint32()
					files[i].attr = &v
				}
			}
		default:
			continue // padding, comments, start positions and unknown properties
		}
		if q.err == nil && q.left() != 0 {
			q.invalid("a property as long as it declares")
		}
		if q.err != nil {
			p.fail(q.err)
		}
	}
	if p.err == nil && len(files)-len(empty) != substreams {
		p.invalid("as many files with content as the folders hold")
	}
	return files
}

func (p *parser) external() {
	if p.byte() != 0 {
		p.fail(unsupported("", "file properties stored in an additional stream"))
	}
}

func (p *parser) names(files []file) {
	p.external()
	rest := p.bytes(uint64(p.left()))
	for i := range files {
		n := 0
		for {
			if n+1 >= len(rest) {
				p.invalid("a zero-terminated name for every file")
				return
			}
			if rest[n] == 0 && rest[n+1] == 0 {
				break
			}
			n += 2
		}
		// Every UTF-16 unit is at least a byte of UTF-8.
		if err := core.CheckNameLength(p.cfg.limits, formatName, n/2); err != nil {
			p.fail(err)
			return
		}
		files[i].raw, rest = rest[:n], rest[n+2:]
	}
	if len(rest) != 0 {
		p.invalid("no data after the last name")
	}
}

// decodeName turns UTF-16LE into a string; a surrogate without its pair becomes
// U+FFFD.
func decodeName(raw []byte) string {
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(u))
}
