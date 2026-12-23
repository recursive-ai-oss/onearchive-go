package deflate

import "encoding/binary"

// updateAdler continues an Adler-32 (RFC 1950 9), which hash/adler32 cannot do
// from a value. It adds eight bytes at a time in the four 16-bit lanes of a
// word.
func updateAdler(sum uint32, p []byte) uint32 {
	const (
		mod   = 65521
		block = 128
		// At most 5552 bytes keep s2 inside 32 bits; this is the whole
		// blocks among them.
		span  = 5552 / block * block
		bytes = 0x00ff00ff00ff00ff
		words = 0x0000ffff0000ffff
		// Multiplying by this leaves 4a+3b+2c+d of the lanes a, b, c, d, the
		// lowest first, in the top lane.
		weights = 0x0004000300020001
	)
	s1, s2 := sum&0xffff, sum>>16
	for len(p) >= block {
		q := p[:min(len(p), span)&^(block-1)]
		p = p[len(q):]
		for len(q) >= block {
			v := (*[block]byte)(q)
			q = q[block:]
			// The bytes at even and at odd places, by lane, and what they had
			// come to before each word. No lane passes 61200.
			var even, odd, before uint64
			for i := 0; i <= block-8; i += 8 {
				w := binary.LittleEndian.Uint64(v[i : i+8])
				before += even + odd
				even += w & bytes
				odd += w >> 8 & bytes
			}
			sumOdd := lanes(odd&words + odd>>16&words)
			weighted := 2*(uint32(even*weights>>48)+uint32(odd*weights>>48)) - sumOdd
			s2 += block*s1 + 8*lanes(before&words+before>>16&words) + weighted
			s1 += lanes(even&words+even>>16&words) + sumOdd
		}
		s1 %= mod
		s2 %= mod
	}
	for _, c := range p {
		s1 += uint32(c)
		s2 += s1
	}
	return s2%mod<<16 | s1%mod
}

// lanes adds the two 32-bit halves of x.
func lanes(x uint64) uint32 { return uint32(x) + uint32(x>>32) }
