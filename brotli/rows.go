package brotli

import (
	"encoding/binary"
)

// rowWidth is how many positions a row of a rowTable remembers: as many as
// fit, with their tags, in a cache line of 64 bytes.
const rowWidth = 12

// hashRow holds the latest positions that share a hash, in a ring, with a byte
// more of the hash for each, so that a search reads the input only where that
// byte agrees. The newest is at head.
type hashRow struct {
	// A byte for each position, in the low rowWidth bytes, and head in the
	// highest.
	tags [2]uint64
	pos  [rowWidth]uint32
}

func (r *hashRow) head() uint { return uint(r.tags[1] >> 56) }

// rowTable finds matches for the middle qualities: one row is a few cache
// lines, where a chain of positions is a cache miss a step.
type rowTable struct {
	positions
	rows  []hashRow
	shift uint // 64 less the row and tag bits
	drop  uint // bits of the next 8 bytes left out of the hash
}

func (t *rowTable) init(hashBytes, rowBits int) {
	t.shift, t.drop = uint(64-rowBits-8), uint(64-8*hashBytes)
	if len(t.rows) != 1<<rowBits {
		t.rows = make([]hashRow, 1<<rowBits)
	}
}

func (t *rowTable) reset() {
	if t.start() {
		clear(t.rows)
	}
}

func (t *rowTable) slideBy(n int) {
	by := t.slide(n)
	if by == 0 {
		return
	}
	for r := range t.rows {
		lower(t.rows[r].pos[:], by)
	}
}

// row returns the row and the tag of the 8 bytes v.
func (t *rowTable) row(v uint64) (*hashRow, uint8) {
	h := v << (t.drop & 63) * hashMultiplier8 >> (t.shift & 63)
	return &t.rows[uint(h>>8)&uint(len(t.rows)-1)], uint8(h)
}

func (r *hashRow) add(tag uint8, pos uint32) {
	at := r.head() - 1
	if at >= rowWidth {
		at = rowWidth - 1
	}
	r.pos[at] = pos
	s := at & 7 * 8
	r.tags[at>>3&1] = r.tags[at>>3&1]&^(0xff<<s) | uint64(tag)<<s
	r.tags[1] = r.tags[1]&(1<<56-1) | uint64(at)<<56
}

// matching returns a bit for every entry with the tag, the newest lowest.
func (r *hashRow) matching(tag uint8) uint {
	const low7, ones, gather = 0x7f7f7f7f7f7f7f7f, 0x0101010101010101, 0x0002040810204081
	want := ones * uint64(tag)
	a, b := r.tags[0]^want, r.tags[1]^want
	// The top bit of each byte that is zero.
	a = ^((a&low7 + low7) | a | low7)
	b = ^((b&low7 + low7) | b | low7)
	mask := (uint(a*gather>>56) | uint(b*gather>>56)<<8) & (1<<rowWidth - 1)
	head := r.head()
	return (mask>>head | mask<<(rowWidth-head)) & (1<<rowWidth - 1)
}

// at returns the position of the entry with bit k of matching.
func (r *hashRow) at(head, k uint) uint32 {
	slot := head + k
	if slot >= rowWidth {
		slot -= rowWidth
	}
	return r.pos[slot%rowWidth]
}

// insert enters data[i], which needs 8 bytes to hash.
func (t *rowTable) insert(data []byte, i int) {
	r, tag := t.row(binary.LittleEndian.Uint64(data[i:]))
	r.add(tag, t.off+uint32(i))
}
