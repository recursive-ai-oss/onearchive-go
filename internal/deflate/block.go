package deflate

import "recursiveai.org/go/onearchive/flate/flatecore"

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
	fixedOnly bool

	block      flatecore.Block
	splitter   flatecore.Splitter
	next       int // item count of the next check
	start, pos int // the input the block covers
}

func (b *blockWriter) begin(pos int) {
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

// check ends the block if it is full or if the symbols since the last check are
// unlike those before.
func (b *blockWriter) check(in []byte) {
	split := b.block.Len() >= maxItems
	if !split {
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
