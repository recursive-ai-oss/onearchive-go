package lz4

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"

	"recursiveai.org/go/onearchive/internal/core"
)

// The compression levels.
const (
	// MinLevel is the fastest level.
	MinLevel = -65536
	// DefaultLevel is the level of the lz4 tool without options.
	DefaultLevel = 1
	// MaxLevel gives the smallest output.
	MaxLevel = 12
)

// defaultMaxBlockOutput bounds DecompressBlock when Limits.MaxTotalSize is zero.
const defaultMaxBlockOutput = 64 << 20

var errBlockInput = errors.New("lz4: block input longer than 2113929216 bytes")

func checkLevel(level int) error {
	if level < MinLevel || level > MaxLevel {
		return levelError(level)
	}
	return nil
}

// CompressBlockBound returns the most bytes a block of n input bytes can take.
// A negative n is not refused: the result is n + n/255 + 16 all the same, the
// division rounding toward zero.
func CompressBlockBound(n int) int { return n + n/255 + 16 }

// BlockEncoder compresses blocks with one set of options, keeping its tables
// between calls. Append makes independent blocks. AppendWindow makes blocks of
// a stream, each of which may refer to what came before it in a window the
// caller keeps. It is not safe for concurrent use. The zero value is not
// usable; call NewBlockEncoder or NewFastBlockEncoder.
type BlockEncoder struct {
	c    *compressor
	dict *Dictionary
	buf  []byte // the dictionary, then the first block of a window
}

// NewBlockEncoder returns an encoder for the level. The only option that
// applies to blocks is WithWriterDictionary; the others are ignored.
func NewBlockEncoder(level int, opts ...WriterOption) (*BlockEncoder, error) {
	if err := checkLevel(level); err != nil {
		return nil, err
	}
	cfg := newWriterConfig(opts)
	e := &BlockEncoder{c: getCompressor(level)}
	e.SetDictionary(cfg.dict)
	return e, nil
}

// The parameters of the fast finder, which the levels below 2 use.
const (
	MaxAcceleration = 65537 // that of MinLevel
	MinHashLog      = 8
	DefaultHashLog  = fastLog // that of the levels
	MaxHashLog      = 20
)

// NewFastBlockEncoder returns an encoder with the fast finder, one hash table
// of positions, tuned past what a level offers.
//
// acceleration, from 1 to MaxAcceleration, is how quickly the search steps over
// data without matches; level 1 is 1 and level -n is n+1. The table has
// 1<<hashLog entries of 4 bytes, hashLog from MinHashLog to MaxHashLog. stride,
// if not 0, also indexes every stride-th position inside each match, which
// costs time and finds more. NewFastBlockEncoder(1, DefaultHashLog, 0) gives
// the blocks of level 1.
func NewFastBlockEncoder(acceleration, hashLog, stride int, opts ...WriterOption) (*BlockEncoder, error) {
	if acceleration < 1 || acceleration > MaxAcceleration || hashLog < MinHashLog || hashLog > MaxHashLog || stride < 0 {
		return nil, core.Invalid(errors.New("lz4: acceleration must be 1 to 65537, the hash log 8 to 20 and the stride not negative"))
	}
	cfg := newWriterConfig(opts)
	e := &BlockEncoder{c: &compressor{
		level:  1 - acceleration,
		base:   windowSize,
		fast:   make([]uint32, 1<<hashLog),
		shift:  uint8(64 - hashLog),
		stride: stride,
	}}
	e.SetDictionary(cfg.dict)
	return e, nil
}

// SetDictionary sets the dictionary, nil for none. It stands in for the history
// of each block that has none: every block of Append, and those of AppendWindow
// that start at 0.
func (e *BlockEncoder) SetDictionary(d *Dictionary) {
	e.dict, e.buf = d, e.buf[:0]
	if d != nil {
		e.buf = append(e.buf, d.data...)
	}
}

// Append appends the block for src to dst. An empty src gives the one-byte
// block of no data. Spare capacity of dst may be overwritten beyond the result,
// and dst must not overlap src. It fails only for an input above 2113929216
// bytes.
func (e *BlockEncoder) Append(dst, src []byte) ([]byte, error) {
	return e.AppendWindow(dst, src, 0)
}

// AppendWindow appends to dst the block for window[start:], which may refer
// back into window[:start], the history. Spare capacity of dst may be
// overwritten beyond the result, and dst must not overlap window.
//
// With start 0 there is no history: the block is independent, apart from the
// dictionary, and the same as a new encoder's. With start above 0, window[:start]
// must be what the previous calls have compressed, as far back as it is kept:
// append to the same window, and tell Rebase when bytes are dropped from its
// front. History that is not so is used safely, but may be missed; a block is
// always valid for the window it was made from. A decoder needs the last 64 KiB
// of the history.
//
// It fails if start is outside the window, or the window is longer than
// 2113929216 bytes.
func (e *BlockEncoder) AppendWindow(dst, window []byte, start int) ([]byte, error) {
	if len(window) > maxBlockInput {
		return dst, errBlockInput
	}
	if start < 0 || start > len(window) {
		return dst, errors.New("lz4: the start of a block is outside its window")
	}
	c := e.c
	if start > 0 {
		return c.compress(dst, window, start), nil
	}
	if e.dict == nil {
		c.reset()
		return c.compress(dst, window, 0), nil
	}
	if c.level < 2 && len(c.fast) != 1<<fastLog {
		// The dictionary's prepared table is of the default size.
		c.reset()
		c.index(e.dict.data)
	} else {
		c.loadDictionary(e.dict)
	}
	n := len(e.dict.data)
	e.buf = append(e.buf[:n], window...)
	dst = c.compress(dst, e.buf, n)
	// The next block's window does not hold the dictionary.
	c.slide(n)
	c.extent = len(window)
	return dst, nil
}

// Rebase tells the encoder that the first removed bytes of the window have been
// dropped, so the window of the next call starts that much later. removed must
// be from 0 to the length of the last window, less what Rebase has removed
// since.
func (e *BlockEncoder) Rebase(removed int) error {
	if removed < 0 || removed > e.c.extent {
		return errors.New("lz4: Rebase of more bytes than the window has, or fewer than none")
	}
	e.c.slide(removed)
	e.c.extent -= removed
	return nil
}

// AppendPrefixed appends the decoded length of src as an unsigned LEB128 number
// and then the block for src, the unit CompressPrefixedBlock writes and
// DecompressPrefixedBlock reads. Like Append it uses nothing of earlier calls
// but the memory and the dictionary, dst must not overlap src, and it fails only
// for an input above 2113929216 bytes, leaving dst as it was.
func (e *BlockEncoder) AppendPrefixed(dst, src []byte) ([]byte, error) {
	out, err := e.Append(binary.AppendUvarint(dst, uint64(len(src))), src)
	if err != nil {
		return dst, err
	}
	return out, nil
}

// Reset drops all history, keeping the dictionary and the memory.
func (e *BlockEncoder) Reset() { e.c.reset() }

// CompressBlock appends the block for src to dst, as a new BlockEncoder would.
// The block holds neither its own size nor the decoded size; the caller keeps
// them. To reuse state across many blocks, use a BlockEncoder.
func CompressBlock(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	e, err := NewBlockEncoder(level, opts...)
	if err != nil {
		return dst, err
	}
	dst, err = e.Append(dst, src)
	putCompressor(e.c)
	return dst, err
}

// CompressPrefixedBlock appends the decoded length of src as an unsigned
// LEB128 number and then its block: a self-contained unit, smaller than a
// frame, that DecompressPrefixedBlock reads. It is not the LZ4 frame format.
func CompressPrefixedBlock(dst, src []byte, level int, opts ...WriterOption) ([]byte, error) {
	if err := checkLevel(level); err != nil {
		return dst, err
	}
	return CompressBlock(binary.AppendUvarint(dst, uint64(len(src))), src, level, opts...)
}

// blockLimits resolves the output limit and dictionary of the block decoders.
func blockLimits(opts []ReaderOption) (limit int, dict []byte) {
	cfg := newReaderConfig(opts)
	n := core.Resolve(cfg.limits.MaxTotalSize, defaultMaxBlockOutput)
	limit = int(min(n, int64(math.MaxInt-64)))
	if cfg.dict != nil {
		dict = cfg.dict.data
	}
	return limit, dict
}

func blockError(at int, status blockStatus, limit int) error {
	switch status {
	case blockOverflow:
		return &LimitError{Format: "lz4", Limit: "MaxTotalSize", Max: int64(limit), Value: int64(limit) + 1}
	case blockTruncated:
		return &FormatError{Format: "lz4", Offset: int64(at), Expected: status.expected(), Err: errTruncated}
	}
	return formatError(int64(at), status.expected())
}

// DecodedBlockSize validates src and returns the number of bytes it decodes to,
// without decoding it. The options are those of DecompressBlock.
func DecodedBlockSize(src []byte, opts ...ReaderOption) (int, error) {
	limit, dict := blockLimits(opts)
	n, at, status := measureBlock(src, len(dict), limit)
	if status != blockOK {
		return 0, blockError(at, status, limit)
	}
	return n, nil
}

// DecompressBlock appends the decoded content of one block to dst. src must be
// exactly the block. The output is limited to Limits.MaxTotalSize, by default
// 64 MiB, and is measured before memory is allocated for it. WithDictionary
// supplies the dictionary, or for a block that continues earlier output, its
// last 64 KiB; other options but WithLimits are ignored. dst must not overlap
// src. On an error dst is returned as it was.
func DecompressBlock(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	limit, dict := blockLimits(opts)
	size, at, status := measureBlock(src, len(dict), limit)
	if status != blockOK {
		return dst, blockError(at, status, limit)
	}
	out := slices.Grow(dst, size)
	room := out[len(out) : len(out)+size]
	if _, at, status = decodeBlock(room, 0, src, dict); status != blockOK {
		return dst, blockError(at, status, limit)
	}
	return out[:len(out)+size], nil
}

// PrefixedBlockSize reads the length prefix of a prefixed block: the decoded
// size and the bytes the prefix takes. ok is false if src does not start with a
// complete length. The block itself is not examined.
func PrefixedBlockSize(src []byte) (size int64, prefix int, ok bool) {
	v, n := binary.Uvarint(src)
	if n <= 0 || v > math.MaxInt64 {
		return 0, 0, false
	}
	return int64(v), n, true
}

// DecompressPrefixedBlock appends the content of a block written by
// CompressPrefixedBlock to dst, with the limits and options of
// DecompressBlock. The block must decode to exactly the declared length.
func DecompressPrefixedBlock(dst, src []byte, opts ...ReaderOption) ([]byte, error) {
	size, n, ok := PrefixedBlockSize(src)
	if !ok {
		return dst, formatError(0, "a length prefix")
	}
	limit, dict := blockLimits(opts)
	if size > int64(limit) {
		return dst, &LimitError{Format: "lz4", Limit: "MaxTotalSize", Max: int64(limit), Value: size}
	}
	block := src[n:]
	// Each input byte adds at most 255 bytes of output, so a larger claim is
	// false and is refused before allocating for it.
	if size/255 > int64(len(block)) {
		return dst, formatError(0, "a length the block can reach")
	}
	out := slices.Grow(dst, int(size))
	end, at, status := decodeBlock(out[len(out):len(out)+int(size)], 0, block, dict)
	if status == blockOK && end != int(size) {
		return dst, formatError(int64(len(src)), "as many bytes as the length prefix declares")
	}
	if status != blockOK {
		if status == blockTruncated {
			return dst, blockError(n+at, status, limit)
		}
		return dst, formatError(int64(n+at), status.expected())
	}
	return out[:len(out)+int(size)], nil
}
