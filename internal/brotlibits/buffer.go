package brotlibits

import "encoding/binary"

// Buffer reads bits least significant first (RFC 7932 1.5.1). A read that
// needs more input than there is sets Short and takes nothing; the caller then
// returns to a mark and tries again once it has more.
type Buffer struct {
	In    []byte
	IP    int    // next byte of In to load
	Val   uint64 // the low NB bits are the next bits of input
	NB    uint
	Short bool
}

// Mark is a place a Buffer can return to.
type Mark struct {
	ip  int
	val uint64
	nb  uint
}

// Mark returns the current place.
func (r *Buffer) Mark() Mark { return Mark{r.IP, r.Val, r.NB} }

// Restore returns to m and forgets that input ran short.
func (r *Buffer) Restore(m Mark) { r.IP, r.Val, r.NB, r.Short = m.ip, m.val, m.nb, false }

// Fill loads at least 56 bits, or all there are.
func (r *Buffer) Fill() {
	if ip := r.IP; ip >= 0 && ip <= len(r.In)-8 {
		// The bits loaded above nb are the next ones of the input, so loading
		// them again later changes nothing.
		r.Val |= binary.LittleEndian.Uint64(r.In[ip:]) << (r.NB & 63)
		r.IP = ip + int((63-r.NB)>>3)
		r.NB |= 56
		return
	}
	for r.NB <= 56 && r.IP < len(r.In) {
		r.Val |= uint64(r.In[r.IP]) << r.NB
		r.IP++
		r.NB += 8
	}
}

// Read returns the next n bits, n <= 32.
func (r *Buffer) Read(n uint) uint32 {
	if r.NB < n {
		r.Fill()
		if r.NB < n {
			r.Short = true
			return 0
		}
	}
	v := uint32(r.Val & (1<<n - 1))
	r.Val >>= n
	r.NB -= n
	return v
}

// Symbol decodes one symbol with a table of AppendTable.
func (r *Buffer) Symbol(table []uint32) int {
	if r.NB < MaxCodeLength {
		r.Fill()
	}
	s, k := Lookup(table, r.Val)
	n := uint(k)
	if n > r.NB {
		r.Short = true
		return 0
	}
	r.Val >>= n
	r.NB -= n
	return s
}

// Align skips to the next byte boundary and reports whether the bits skipped
// were all zero, as the format requires.
func (r *Buffer) Align() bool {
	k := r.NB & 7
	v := r.Val & (1<<k - 1)
	r.Val >>= k
	r.NB -= k
	return v == 0
}

// Pos returns the number of bytes of In used, a partly read byte included.
func (r *Buffer) Pos() int { return r.IP - int(r.NB>>3) }

// Unload gives the whole bytes held back to In, so that they can be taken
// directly. The reader must be at a byte boundary.
func (r *Buffer) Unload() {
	r.IP = r.Pos()
	r.Val, r.NB = 0, 0
}
