package checksum

import (
	"encoding/binary"
	"hash"

	"recursiveai.org/go/onearchive/internal/xxhash"
)

// XXH32 returns the 32-bit xxHash of data with the given seed; the customary
// seed is 0.
func XXH32(data []byte, seed uint32) uint32 { return xxhash.Sum32(data, seed) }

// XXH64 returns the 64-bit xxHash of data with the given seed; the customary
// seed is 0.
func XXH64(data []byte, seed uint64) uint64 { return xxhash.Sum64(data, seed) }

// NewXXH32 returns a hash.Hash32 that computes XXH32 with the given seed. Sum
// appends the value most significant byte first, the xxHash specification's
// canonical form. Reset keeps the seed. Write never returns an error, and Sum32
// leaves the state as it is, so writing may go on afterwards.
func NewXXH32(seed uint32) hash.Hash32 {
	d := &digest32{seed: seed}
	d.Reset()
	return d
}

// NewXXH64 returns a hash.Hash64 that computes XXH64 with the given seed. It
// behaves as the hash of NewXXH32 does.
func NewXXH64(seed uint64) hash.Hash64 {
	d := &digest64{seed: seed}
	d.Reset()
	return d
}

type digest32 struct {
	s    xxhash.State32
	seed uint32
}

func (d *digest32) Write(p []byte) (int, error) { d.s.Write(p); return len(p), nil }
func (d *digest32) Sum32() uint32               { return d.s.Sum32() }
func (d *digest32) Sum(b []byte) []byte         { return binary.BigEndian.AppendUint32(b, d.s.Sum32()) }
func (d *digest32) Reset()                      { d.s.Reset(d.seed) }
func (d *digest32) Size() int                   { return 4 }
func (d *digest32) BlockSize() int              { return 16 }

type digest64 struct {
	s    xxhash.State64
	seed uint64
}

func (d *digest64) Write(p []byte) (int, error) { d.s.Write(p); return len(p), nil }
func (d *digest64) Sum64() uint64               { return d.s.Sum64() }
func (d *digest64) Sum(b []byte) []byte         { return binary.BigEndian.AppendUint64(b, d.s.Sum64()) }
func (d *digest64) Reset()                      { d.s.Reset(d.seed) }
func (d *digest64) Size() int                   { return 8 }
func (d *digest64) BlockSize() int              { return 32 }
