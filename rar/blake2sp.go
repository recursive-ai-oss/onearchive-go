package rar

import (
	"encoding/binary"
	"math/bits"
)

// BLAKE2sp, the file hash of RAR 5: eight BLAKE2s leaves that take the 64-byte
// blocks of the input in turn, and a root that hashes their digests (the BLAKE2
// paper, 2.8 and 2.11; BLAKE2s itself is RFC 7693).

const (
	blake2Block  = 64
	blake2Leaves = 8
	blake2Stride = blake2Block * blake2Leaves
)

// The initialisation vector and message schedule of BLAKE2s (RFC 7693 2.6 and 2.7).
var blake2IV = [8]uint32{0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A, 0x510E527F, 0x9B05688C, 0x1F83D9AB, 0x5BE0CD19}

var blake2Sigma = [10][16]uint8{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
	{11, 8, 12, 0, 5, 2, 15, 13, 10, 14, 3, 6, 7, 1, 9, 4},
	{7, 9, 3, 1, 13, 12, 11, 14, 2, 6, 5, 10, 4, 0, 15, 8},
	{9, 0, 5, 7, 2, 4, 10, 15, 14, 1, 11, 12, 6, 8, 3, 13},
	{2, 12, 6, 10, 0, 11, 8, 3, 4, 13, 7, 5, 15, 14, 1, 9},
	{12, 5, 1, 15, 14, 13, 4, 10, 0, 7, 6, 3, 9, 2, 8, 11},
	{13, 11, 7, 14, 12, 1, 3, 9, 5, 0, 15, 4, 8, 6, 2, 10},
	{6, 15, 14, 9, 11, 3, 0, 8, 12, 2, 13, 7, 1, 4, 10, 5},
	{10, 2, 8, 4, 7, 6, 1, 5, 15, 11, 9, 14, 3, 12, 13, 0},
}

// blake2s is one node of the tree.
type blake2s struct {
	h [8]uint32
	t uint64 // bytes compressed, the current block included
}

// init sets the parameter block: 32-byte digests, no key, fanout 8, depth 2,
// unlimited leaf length, inner length 32.
func (s *blake2s) init(offset, depth uint32) {
	s.h, s.t = blake2IV, 0
	s.h[0] ^= 32 | blake2Leaves<<16 | 2<<24
	s.h[2] ^= offset
	s.h[3] ^= depth<<16 | 32<<24
}

// compress is the function F of RFC 7693 3.2. last marks the node's final
// block, lastNode that of the final node of a level.
func (s *blake2s) compress(block *[blake2Block]byte, n int, last, lastNode bool) {
	var m [16]uint32
	for i := range m {
		m[i] = binary.LittleEndian.Uint32(block[4*i:])
	}
	s.t += uint64(n)
	var v [16]uint32
	copy(v[:8], s.h[:])
	copy(v[8:], blake2IV[:])
	v[12] ^= uint32(s.t)
	v[13] ^= uint32(s.t >> 32)
	if last {
		v[14] = ^v[14]
		if lastNode {
			v[15] = ^v[15]
		}
	}
	g := func(a, b, c, d int, x, y uint32) {
		v[a] += v[b] + x
		v[d] = bits.RotateLeft32(v[d]^v[a], -16)
		v[c] += v[d]
		v[b] = bits.RotateLeft32(v[b]^v[c], -12)
		v[a] += v[b] + y
		v[d] = bits.RotateLeft32(v[d]^v[a], -8)
		v[c] += v[d]
		v[b] = bits.RotateLeft32(v[b]^v[c], -7)
	}
	for i := range blake2Sigma {
		o := &blake2Sigma[i]
		g(0, 4, 8, 12, m[o[0]&15], m[o[1]&15])
		g(1, 5, 9, 13, m[o[2]&15], m[o[3]&15])
		g(2, 6, 10, 14, m[o[4]&15], m[o[5]&15])
		g(3, 7, 11, 15, m[o[6]&15], m[o[7]&15])
		g(0, 5, 10, 15, m[o[8]&15], m[o[9]&15])
		g(1, 6, 11, 12, m[o[10]&15], m[o[11]&15])
		g(2, 7, 8, 13, m[o[12]&15], m[o[13]&15])
		g(3, 4, 9, 14, m[o[14]&15], m[o[15]&15])
	}
	for i := range s.h {
		s.h[i] ^= v[i] ^ v[i+8]
	}
}

// blake2sp hashes a stream. reset it before use.
type blake2sp struct {
	leaf [blake2Leaves]blake2s
	buf  [2 * blake2Stride]byte // input held back: a leaf's last block is marked
	n    int
}

func (s *blake2sp) reset() {
	for i := range s.leaf {
		s.leaf[i].init(uint32(i), 0)
	}
	s.n = 0
}

func (s *blake2sp) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if s.n == len(s.buf) {
			// Every leaf has another block in the second half.
			for i := range s.leaf {
				s.leaf[i].compress((*[blake2Block]byte)(s.buf[i*blake2Block:]), blake2Block, false, false)
			}
			s.n = copy(s.buf[:], s.buf[blake2Stride:])
		}
		k := copy(s.buf[s.n:], p)
		s.n += k
		p = p[k:]
	}
	return total, nil
}

// sum returns the digest of what was written. More may be written afterwards.
func (s *blake2sp) sum() [32]byte {
	var root blake2s
	root.init(0, 1)
	var digests [blake2Leaves * 32]byte
	for i := range s.leaf {
		var block [blake2Block]byte
		first, second := i*blake2Block, i*blake2Block+blake2Stride
		n, leaf := 0, s.leaf[i]
		if first < s.n {
			n = copy(block[:], s.buf[first:min(s.n, first+blake2Block)])
		}
		if second < s.n {
			leaf.compress(&block, n, false, false)
			clear(block[:])
			n = copy(block[:], s.buf[second:min(s.n, second+blake2Block)])
		}
		leaf.compress(&block, n, true, i == blake2Leaves-1)
		for j, w := range leaf.h {
			binary.LittleEndian.PutUint32(digests[i*32+j*4:], w)
		}
	}
	for at := 0; at < len(digests); at += blake2Block {
		last := at+blake2Block == len(digests)
		root.compress((*[blake2Block]byte)(digests[at:]), blake2Block, last, last)
	}
	var out [32]byte
	for j, w := range root.h {
		binary.LittleEndian.PutUint32(out[j*4:], w)
	}
	return out
}
