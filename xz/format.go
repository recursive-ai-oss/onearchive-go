package xz

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/crc64"

	"recursiveai.org/go/onearchive/filter"
)

// Section numbers are those of the xz file format specification.

const (
	headerSize = 12 // of a stream header and of a stream footer
	magic      = "\xFD7zXZ\x00"
	footer     = "YZ"

	lzma2ID = 0x21
	deltaID = 0x03
	// MaxFilters is the longest filter chain of a block, LZMA2 included.
	MaxFilters = 4
)

// Check is the kind of integrity check kept of every block's data. Its value is
// the check's ID in the format.
type Check uint8

// The checks that can be computed. CheckCRC64 is the default.
const (
	CheckNone   Check = 0
	CheckCRC32  Check = 1
	CheckCRC64  Check = 4
	CheckSHA256 Check = 10
)

// Size returns how many bytes the check takes in a block (2.1.1.2). It is known
// for the reserved IDs too, up to 15.
func (c Check) Size() int {
	if c == 0 || c > 15 {
		return 0
	}
	return 4 << ((c - 1) / 3)
}

// String returns the name of the check.
func (c Check) String() string {
	switch c {
	case CheckNone:
		return "none"
	case CheckCRC32:
		return "CRC-32"
	case CheckCRC64:
		return "CRC-64"
	case CheckSHA256:
		return "SHA-256"
	}
	return fmt.Sprintf("check %d", uint8(c))
}

func (c Check) known() bool {
	return c == CheckNone || c == CheckCRC32 || c == CheckCRC64 || c == CheckSHA256
}

var crc64Table = crc64.MakeTable(crc64.ECMA)

// digest computes one check.
type digest struct {
	check Check
	crc32 uint32
	crc64 uint64
	sha   hash.Hash
}

func (d *digest) reset(c Check) {
	d.check, d.crc32, d.crc64 = c, 0, 0
	if c == CheckSHA256 {
		if d.sha == nil {
			d.sha = sha256.New()
		}
		d.sha.Reset()
	}
}

func (d *digest) write(p []byte) {
	switch d.check {
	case CheckCRC32:
		d.crc32 = crc32.Update(d.crc32, crc32.IEEETable, p)
	case CheckCRC64:
		d.crc64 = crc64.Update(d.crc64, crc64Table, p)
	case CheckSHA256:
		d.sha.Write(p)
	}
}

// sum appends the check field of the data written.
func (d *digest) sum(dst []byte) []byte {
	switch d.check {
	case CheckCRC32:
		return binary.LittleEndian.AppendUint32(dst, d.crc32)
	case CheckCRC64:
		return binary.LittleEndian.AppendUint64(dst, d.crc64)
	case CheckSHA256:
		return d.sha.Sum(dst)
	}
	return dst
}

// Filter is a transform applied to a block's data before LZMA2: the branch
// converter of Arch, or, if Arch is 0, the Delta filter.
type Filter struct {
	Arch        filter.Arch
	StartOffset uint32 // of a branch converter: a multiple of its alignment
	Distance    int    // of a Delta filter: 1 to filter.MaxDistance
}

func (f Filter) converter(encode bool) (filter.Converter, error) {
	switch {
	case f.Arch == 0 && encode:
		return filter.NewDeltaEncoder(f.Distance)
	case f.Arch == 0:
		return filter.NewDeltaDecoder(f.Distance)
	case encode:
		return filter.NewEncoder(f.Arch, f.StartOffset)
	}
	return filter.NewDecoder(f.Arch, f.StartOffset)
}

// appendFlags appends the Filter Flags of f (3.1.5, 5.3).
func (f Filter) appendFlags(dst []byte) []byte {
	switch {
	case f.Arch == 0:
		return append(dst, deltaID, 1, byte(f.Distance-1))
	case f.StartOffset == 0:
		return append(dst, byte(f.Arch), 0)
	}
	return binary.LittleEndian.AppendUint32(append(dst, byte(f.Arch), 4), f.StartOffset)
}

// chain runs the converters of one block, one after another, over one buffer:
// each works on what the one before it is done with.
type chain struct {
	converters []filter.Converter
	done       [MaxFilters - 1]int // bytes at the start of the buffer each is done with
}

func (c *chain) reset() { c.converters, c.done = c.converters[:0], [MaxFilters - 1]int{} }

// convert converts what it can of b and returns how many bytes are final. With
// final there is no more data, and all of them are.
func (c *chain) convert(b []byte, final bool) int {
	limit := len(b)
	for i, f := range c.converters {
		c.done[i] += f.Convert(b[c.done[i]:limit])
		if final {
			c.done[i] = limit // what a converter holds back stays as it is
		}
		limit = c.done[i]
	}
	return limit
}

// drop forgets n final bytes removed from the start of the buffer.
func (c *chain) drop(n int) {
	for i := range c.converters {
		c.done[i] -= n
	}
}

// appendVLI appends a multibyte integer (1.2).
func appendVLI(dst []byte, v uint64) []byte { return binary.AppendUvarint(dst, v) }

// readVLI reads a multibyte integer from the start of b and returns it and its
// length, or 0 if it is cut short, is over 63 bits or has a needless zero byte.
func readVLI(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 9; i++ {
		v |= uint64(b[i]&0x7F) << (7 * i)
		if b[i] < 0x80 {
			if b[i] == 0 && i > 0 {
				break
			}
			return v, i + 1
		}
	}
	return 0, 0
}

// appendCRC32 appends the CRC-32 of dst[from:].
func appendCRC32(dst []byte, from int) []byte {
	return binary.LittleEndian.AppendUint32(dst, crc32.ChecksumIEEE(dst[from:]))
}
