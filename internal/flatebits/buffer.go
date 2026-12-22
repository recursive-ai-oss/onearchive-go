package flatebits

// Buffer reads bits, least significant first (RFC 1951 3.1.1), from
// In[IP:IEnd]. Bits above NB in B are zero.
type Buffer struct {
	In       []byte
	IP, IEnd int
	B        uint64
	NB       uint32
}

// Fill moves input bytes into B until it holds at least 56 bits or the input is
// used up.
func (s *Buffer) Fill() {
	for s.NB < 56 && s.IP < s.IEnd {
		s.B |= uint64(s.In[s.IP]) << (s.NB & 63)
		s.IP++
		s.NB += 8
	}
}

// Take removes n bits, at most 32 and at most NB, and returns them.
func (s *Buffer) Take(n uint32) uint32 {
	v := uint32(s.B & (1<<(n&63) - 1))
	s.B >>= n & 63
	s.NB -= n
	return v
}

// Align drops the bits up to the next byte boundary and returns the whole bytes
// left in B to the input, which must still hold them.
func (s *Buffer) Align() {
	s.IP -= int(s.NB / 8)
	s.B, s.NB = 0, 0
}

// Buffered is the number of unread input bytes on hand.
func (s *Buffer) Buffered() int { return s.IEnd - s.IP + int(s.NB/8) }
