// Package xxhash implements the XXH32 and XXH64 digests of the xxHash
// specification, in one call or over input that arrives in pieces.
package xxhash

import (
	"encoding/binary"
	"math/bits"
)

const (
	prime32x1 uint32 = 0x9E3779B1
	prime32x2 uint32 = 0x85EBCA77
	prime32x3 uint32 = 0xC2B2AE3D
	prime32x4 uint32 = 0x27D4EB2F
	prime32x5 uint32 = 0x165667B1
)

// State32 is a streaming XXH32. Call Reset before use.
type State32 struct {
	v     [4]uint32
	seed  uint32
	total uint64
	n     int
	buf   [16]byte
}

// Reset starts a new digest.
func (s *State32) Reset(seed uint32) {
	s.seed, s.total, s.n = seed, 0, 0
	s.v = [4]uint32{seed + prime32x1 + prime32x2, seed + prime32x2, seed, seed - prime32x1}
}

// Write adds p to the digest.
func (s *State32) Write(p []byte) {
	s.total += uint64(len(p))
	if s.n > 0 {
		c := copy(s.buf[s.n:], p)
		s.n += c
		p = p[c:]
		if s.n < len(s.buf) {
			return
		}
		stripes32(&s.v, s.buf[:])
		s.n = 0
	}
	p = stripes32(&s.v, p)
	s.n = copy(s.buf[:], p)
}

// Sum32 returns the digest of what was written; writing may go on afterwards.
func (s *State32) Sum32() uint32 {
	var h uint32
	if s.total >= 16 {
		h = converge32(&s.v)
	} else {
		h = s.seed + prime32x5
	}
	return finish32(h+uint32(s.total), s.buf[:s.n])
}

// Sum32 returns the XXH32 of b.
func Sum32(b []byte, seed uint32) uint32 {
	n := uint32(len(b))
	h := seed + prime32x5
	if len(b) >= 16 {
		v := [4]uint32{seed + prime32x1 + prime32x2, seed + prime32x2, seed, seed - prime32x1}
		b = stripes32(&v, b)
		h = converge32(&v)
	}
	return finish32(h+n, b)
}

func round32(acc, lane uint32) uint32 {
	return bits.RotateLeft32(acc+lane*prime32x2, 13) * prime32x1
}

// stripes32 consumes the whole 16-byte stripes of b and returns the rest.
func stripes32(v *[4]uint32, b []byte) []byte {
	v1, v2, v3, v4 := v[0], v[1], v[2], v[3]
	for len(b) >= 16 {
		p := (*[16]byte)(b)
		v1 = round32(v1, binary.LittleEndian.Uint32(p[0:4]))
		v2 = round32(v2, binary.LittleEndian.Uint32(p[4:8]))
		v3 = round32(v3, binary.LittleEndian.Uint32(p[8:12]))
		v4 = round32(v4, binary.LittleEndian.Uint32(p[12:16]))
		b = b[16:]
	}
	v[0], v[1], v[2], v[3] = v1, v2, v3, v4
	return b
}

func converge32(v *[4]uint32) uint32 {
	return bits.RotateLeft32(v[0], 1) + bits.RotateLeft32(v[1], 7) +
		bits.RotateLeft32(v[2], 12) + bits.RotateLeft32(v[3], 18)
}

func finish32(h uint32, b []byte) uint32 {
	for ; len(b) >= 4; b = b[4:] {
		h = bits.RotateLeft32(h+binary.LittleEndian.Uint32(b)*prime32x3, 17) * prime32x4
	}
	for _, c := range b {
		h = bits.RotateLeft32(h+uint32(c)*prime32x5, 11) * prime32x1
	}
	h ^= h >> 15
	h *= prime32x2
	h ^= h >> 13
	h *= prime32x3
	return h ^ h>>16
}
