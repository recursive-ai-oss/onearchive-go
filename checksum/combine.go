package checksum

import (
	"errors"
	"hash/adler32"
	"hash/crc32"
	"hash/crc64"
	"strconv"
)

// MaxCombineLength is the longest second piece the Combine functions accept.
const MaxCombineLength int64 = 1 << 60

// CombineCRC32 returns the CRC-32 (IEEE, as in gzip and zip) of the data A
// followed by the data B, from the CRC-32 of each and the length of B in bytes.
// The cost grows with the logarithm of the length. A length below 0 or above
// MaxCombineLength is an error.
func CombineCRC32(a, b uint32, lengthB int64) (uint32, error) {
	return combine(a, b, lengthB, crc32.IEEE)
}

// CombineCRC32C is CombineCRC32 for CRC-32C (crc32.Castagnoli).
func CombineCRC32C(a, b uint32, lengthB int64) (uint32, error) {
	return combine(a, b, lengthB, crc32.Castagnoli)
}

// CombineCRC64 is CombineCRC32 for the CRC-64 of the xz format (crc64.ECMA).
func CombineCRC64(a, b uint64, lengthB int64) (uint64, error) {
	return combine(a, b, lengthB, uint64(crc64.ECMA))
}

// combine works in GF(2)[x] modulo the CRC's polynomial. Because the initial
// and final inversions of these CRCs are equal they cancel, leaving
// crc(A‖B) = crc(A)·x^(8·len(B)) + crc(B). Values and the polynomial are bit
// reflected: the top bit is the coefficient of x^0.
func combine[T uint32 | uint64](a, b T, length int64, poly T) (T, error) {
	if length < 0 || length > MaxCombineLength {
		return 0, errors.New("checksum: length " + strconv.FormatInt(length, 10) + " is outside 0 to 2^60")
	}
	one := ^(^T(0) >> 1) // x^0
	shift, square := one, one>>8
	for n := uint64(length); n != 0; n >>= 1 {
		if n&1 != 0 {
			shift = multiply(shift, square, poly)
		}
		square = multiply(square, square, poly)
	}
	return multiply(a, shift, poly) ^ b, nil
}

// multiply returns a·b modulo the polynomial.
func multiply[T uint32 | uint64](a, b, poly T) T {
	var product T
	for m := ^(^T(0) >> 1); m != 0; m >>= 1 {
		if a&m != 0 {
			product ^= b
		}
		// b = b·x
		if b&1 != 0 {
			b = b>>1 ^ poly
		} else {
			b >>= 1
		}
	}
	return product
}

// UpdateAdler32 returns the Adler-32 of the data summed by sum followed by p,
// as crc32.Update does for a CRC. The sum of no data, where a chain starts, is
// 1, not 0.
func UpdateAdler32(sum uint32, p []byte) uint32 {
	// RFC 1950 8.2: two sums modulo 65521; 5552 bytes is the longest run whose
	// second sum cannot pass 32 bits.
	const modulus, run = 65521, 5552
	if sum == 1 {
		return adler32.Checksum(p)
	}
	s1, s2 := sum&0xffff, sum>>16
	for len(p) > 0 {
		n := min(len(p), run)
		for _, c := range p[:n] {
			s1 += uint32(c)
			s2 += s1
		}
		s1 %= modulus
		s2 %= modulus
		p = p[n:]
	}
	return s2<<16 | s1
}
