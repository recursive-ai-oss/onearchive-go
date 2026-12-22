package brotli

import "encoding/binary"

// bitReader reads bits least significant first (RFC 7932 1.5.1). A read that
// needs more input than there is sets short and takes nothing; the caller then
// returns to a mark and tries again once it has more.
type bitReader struct {
	in    []byte
	ip    int    // next byte of in to load
	val   uint64 // the low nb bits are the next bits of input
	nb    uint
	short bool
}

type bitMark struct {
	ip  int
	val uint64
	nb  uint
}

func (r *bitReader) mark() bitMark     { return bitMark{r.ip, r.val, r.nb} }
func (r *bitReader) restore(m bitMark) { r.ip, r.val, r.nb, r.short = m.ip, m.val, m.nb, false }

// fill loads at least 56 bits, or all there are.
func (r *bitReader) fill() {
	if ip := r.ip; ip >= 0 && ip <= len(r.in)-8 {
		// The bits loaded above nb are the next ones of the input, so loading
		// them again later changes nothing.
		r.val |= binary.LittleEndian.Uint64(r.in[ip:]) << (r.nb & 63)
		r.ip = ip + int((63-r.nb)>>3)
		r.nb |= 56
		return
	}
	for r.nb <= 56 && r.ip < len(r.in) {
		r.val |= uint64(r.in[r.ip]) << r.nb
		r.ip++
		r.nb += 8
	}
}

// read returns the next n bits, n <= 32.
func (r *bitReader) read(n uint) uint32 {
	if r.nb < n {
		r.fill()
		if r.nb < n {
			r.short = true
			return 0
		}
	}
	v := uint32(r.val & (1<<n - 1))
	r.val >>= n
	r.nb -= n
	return v
}

// symbol decodes one symbol with a table of appendTable.
func (r *bitReader) symbol(table []uint32) int {
	if r.nb < maxCodeLength {
		r.fill()
	}
	e := table[r.val&rootMask]
	n := uint(e & 0xff)
	if n > rootBits {
		e = table[int(e>>16)+int(r.val>>rootBits)&(1<<(n-rootBits)-1)]
		n = uint(e & 0xff)
	}
	if n > r.nb {
		r.short = true
		return 0
	}
	r.val >>= n
	r.nb -= n
	return int(e >> 16)
}

// align skips to the next byte boundary and reports whether the bits skipped
// were all zero, as the format requires.
func (r *bitReader) align() bool {
	k := r.nb & 7
	v := r.val & (1<<k - 1)
	r.val >>= k
	r.nb -= k
	return v == 0
}

// pos returns the number of bytes of in used, a partly read byte included.
func (r *bitReader) pos() int { return r.ip - int(r.nb>>3) }

// unload gives the whole bytes held back to in, so that they can be taken
// directly. The reader must be at a byte boundary.
func (r *bitReader) unload() {
	r.ip = r.pos()
	r.val, r.nb = 0, 0
}
