package bzip2

import (
	"slices"

	"recursiveai.org/go/onearchive/bzip2/bzip2core"
)

// encoder turns input into one stream, collected in w: the parts of bzip2core
// put together.
type encoder struct {
	runs      bzip2core.RunEncoder
	sorter    bzip2core.BlockSorter
	w         bzip2core.BlockWriter
	column    []byte
	streamCRC uint32
}

// start begins a stream in out, which may already hold other data. The level
// and code length have been checked.
func (e *encoder) start(out []byte, level, maxLength int) {
	e.w.MaxCodeLength = maxLength
	e.w.Reset(out)
	_ = e.w.WriteHeader(level)
	_ = e.runs.Reset(level)
	e.streamCRC = 0
}

// add takes input up to the point where a block is compressed, or all of it,
// and returns how much it took.
func (e *encoder) add(p []byte) (int, bool) {
	n, full := e.runs.Write(p)
	if full {
		e.endBlock()
	}
	return n, full
}

// finish ends the stream.
func (e *encoder) finish() {
	for e.runs.Flush() {
		e.endBlock()
	}
	if block, _ := e.runs.Block(); len(block) > 0 {
		e.endBlock()
	}
	e.w.WriteEnd(e.streamCRC)
}

// endBlock compresses the collected block and starts the next one. The block
// is within the sizes the parts accept, so they do not fail.
func (e *encoder) endBlock() {
	block, crc := e.runs.Block()
	e.streamCRC = bzip2core.CombineCRC(e.streamCRC, crc)
	e.column = slices.Grow(e.column[:0], len(block))[:len(block)]
	origin, _ := e.sorter.Sort(e.column, block)
	_ = e.w.WriteBlock(e.column, origin, crc)
	e.runs.Next()
}
