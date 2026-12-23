package deflate

import (
	"encoding/binary"

	"recursiveai.org/go/onearchive/flate/flatecore"
	fb "recursiveai.org/go/onearchive/internal/flatebits"
)

const (
	// A block ends after this many literals and matches at the latest, ...
	maxItems = 1 << 15
	// ... and earlier if, after minItems, the symbols change character. That
	// is judged every checkItems.
	minItems   = 4096
	checkItems = 512
)

// blockWriter cuts the literals and matches of a stream into blocks and writes
// each in the smallest form.
type blockWriter struct {
	flatecore.BlockWriter
	fixedOnly  bool
	evenBlocks bool // blocks end only when full, without asking the splitter

	block      flatecore.Block
	tok        *fb.Tokens // what block holds
	splitter   flatecore.Splitter
	next       int // item count of the next check
	start, pos int // the input the block covers
}

func (b *blockWriter) begin(pos int) {
	if b.tok == nil {
		b.tok = fb.TokensOf(&b.block)
	}
	b.block.Reset()
	b.splitter.Reset()
	b.next = minItems
	b.start, b.pos = pos, pos
}

// literals adds in[b.pos:end] as literals. end is the end of the input when
// nothing more is to come.
func (b *blockWriter) literals(in []byte, end int) {
	for b.pos < end {
		n := min(end-b.pos, b.next-b.block.Len())
		b.block.AddLiterals(in[b.pos : b.pos+n])
		b.pos += n
		if b.block.Len() >= b.next && b.pos < len(in) {
			b.check(in)
		} else if b.block.Len() >= b.next {
			b.next += checkItems
		}
	}
}

// match adds a match at b.pos.
func (b *blockWriter) match(in []byte, length, dist int) {
	// The parsers give only matches the format has.
	_ = b.block.AddMatch(length, dist)
	b.pos += length
	if b.block.Len() >= b.next && b.pos < len(in) {
		b.check(in)
	}
}

// sequence adds in[b.pos:at] as literals and then a match of a length and
// distance the format has, as the Block's methods would, in one call.
func (b *blockWriter) sequence(in []byte, at, length, dist int) {
	t := b.tok
	n, have := at-b.pos, len(t.Lits)
	if n >= b.next-have-len(t.Runs)-1 {
		// A check falls due on the way.
		b.literals(in, at)
		b.match(in, length, dist)
		return
	}
	if n > 0 {
		// Most runs of literals are short: sixteen bytes at once, of which only
		// the run's own are kept.
		if n <= 16 && b.pos+16 <= len(in) && cap(t.Lits)-have >= 16 {
			from, to := in[b.pos:b.pos+16], t.Lits[have:have+16]
			binary.LittleEndian.PutUint64(to, binary.LittleEndian.Uint64(from))
			binary.LittleEndian.PutUint64(to[8:], binary.LittleEndian.Uint64(from[8:]))
			t.Lits = t.Lits[:have+n]
		} else {
			t.Lits = append(t.Lits, in[b.pos:at]...)
		}
	}
	t.Runs = append(t.Runs, fb.Run{Lits: t.Pending + uint32(n), Length: uint16(length - 3), Dist: uint16(dist - 1)})
	t.LitFreq[257+int(fb.LengthSym[uint8(min(length-3, 255))])]++
	t.DistFreq[fb.DistSym(dist)&31]++
	t.Pending = 0
	t.Size += n + length
	b.pos = at + length
}

// check ends the block if it is full or if the symbols since the last check are
// unlike those before.
func (b *blockWriter) check(in []byte) {
	split := b.block.Len() >= maxItems
	if !split && !b.evenBlocks {
		// The splitter has its default settings, so no error to report.
		split, _ = b.splitter.ShouldSplit(&b.block)
	}
	if split {
		b.write(in, false)
		return
	}
	b.next = min(b.block.Len()+checkItems, maxItems)
}

// write emits the block and begins the next one. An empty block is written only
// to end the stream.
func (b *blockWriter) write(in []byte, final bool) {
	raw := in[b.start:b.pos]
	if len(raw) == 0 && !final {
		return
	}
	kind := flatecore.Auto
	if b.fixedOnly {
		kind = flatecore.FixedOrStored
	}
	// The block was built from raw, so it cannot be refused.
	_ = b.WriteBlock(kind, &b.block, raw, final)
	if len(raw) > 0 {
		b.begin(b.pos)
	}
}
