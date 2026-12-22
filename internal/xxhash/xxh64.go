package xxhash

import (
	"encoding/binary"
	"math/bits"
)

const (
	prime64x1 uint64 = 0x9E3779B185EBCA87
	prime64x2 uint64 = 0xC2B2AE3D27D4EB4F
	prime64x3 uint64 = 0x165667B19E3779F9
	prime64x4 uint64 = 0x85EBCA77C2B2AE63
	prime64x5 uint64 = 0x27D4EB2F165667C5
)

// State64 is a streaming XXH64. Call Reset before use.
type State64 struct {
	v     [4]uint64
	seed  uint64
	total uint64
	n     int
	buf   [32]byte
}

// Reset starts a new digest.
func (s *State64) Reset(seed uint64) {
	s.seed, s.total, s.n = seed, 0, 0
	s.v = [4]uint64{seed + prime64x1 + prime64x2, seed + prime64x2, seed, seed - prime64x1}
}

// Write adds p to the digest.
func (s *State64) Write(p []byte) {
	s.total += uint64(len(p))
	if s.n > 0 {
		c := copy(s.buf[s.n:], p)
		s.n += c
		p = p[c:]
		if s.n < len(s.buf) {
			return
		}
		stripes64(&s.v, s.buf[:])
		s.n = 0
	}
	p = stripes64(&s.v, p)
	s.n = copy(s.buf[:], p)
}

// Sum64 returns the digest of what was written; writing may go on afterwards.
func (s *State64) Sum64() uint64 {
	var h uint64
	if s.total >= 32 {
		h = converge64(&s.v)
	} else {
		h = s.seed + prime64x5
	}
	return finish64(h+s.total, s.buf[:s.n])
}

// Sum64 returns the XXH64 of b.
func Sum64(b []byte, seed uint64) uint64 {
	n := uint64(len(b))
	h := seed + prime64x5
	if len(b) >= 32 {
		v := [4]uint64{seed + prime64x1 + prime64x2, seed + prime64x2, seed, seed - prime64x1}
		b = stripes64(&v, b)
		h = converge64(&v)
	}
	return finish64(h+n, b)
}

func round64(acc, lane uint64) uint64 {
	return bits.RotateLeft64(acc+lane*prime64x2, 31) * prime64x1
}

// stripes64 consumes the whole 32-byte stripes of b and returns the rest.
func stripes64(v *[4]uint64, b []byte) []byte {
	v1, v2, v3, v4 := v[0], v[1], v[2], v[3]
	for len(b) >= 32 {
		p := (*[32]byte)(b)
		v1 = round64(v1, binary.LittleEndian.Uint64(p[0:8]))
		v2 = round64(v2, binary.LittleEndian.Uint64(p[8:16]))
		v3 = round64(v3, binary.LittleEndian.Uint64(p[16:24]))
		v4 = round64(v4, binary.LittleEndian.Uint64(p[24:32]))
		b = b[32:]
	}
	v[0], v[1], v[2], v[3] = v1, v2, v3, v4
	return b
}

func converge64(v *[4]uint64) uint64 {
	h := bits.RotateLeft64(v[0], 1) + bits.RotateLeft64(v[1], 7) +
		bits.RotateLeft64(v[2], 12) + bits.RotateLeft64(v[3], 18)
	for _, a := range v {
		h = (h^round64(0, a))*prime64x1 + prime64x4
	}
	return h
}

func finish64(h uint64, b []byte) uint64 {
	for ; len(b) >= 8; b = b[8:] {
		h ^= round64(0, binary.LittleEndian.Uint64(b))
		h = bits.RotateLeft64(h, 27)*prime64x1 + prime64x4
	}
	if len(b) >= 4 {
		h ^= uint64(binary.LittleEndian.Uint32(b)) * prime64x1
		h = bits.RotateLeft64(h, 23)*prime64x2 + prime64x3
		b = b[4:]
	}
	for _, c := range b {
		h ^= uint64(c) * prime64x5
		h = bits.RotateLeft64(h, 11) * prime64x1
	}
	h ^= h >> 33
	h *= prime64x2
	h ^= h >> 29
	h *= prime64x3
	return h ^ h>>32
}
