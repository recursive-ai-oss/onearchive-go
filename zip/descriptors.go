package zip

import (
	"bytes"
	"slices"
)

// Where a data descriptor (APPNOTE 4.3.9) stands, its compressed size says
// where the data it closes would have started. Recovery reads the input for
// descriptors once and files them by that start, so that finding the one of an
// entry costs nothing, however many headers ask and however far off it is.

// descriptor is a data descriptor, or what reads as one.
type descriptor struct {
	at     int64 // of its signature; without one, of what follows it
	end    int64
	crc    uint32
	size   uint64
	width  int // of a size field: 4 or 8
	signed bool
}

type descriptorIndex struct {
	next    int64 // the first position not yet looked at
	byStart map[int64][]descriptor
	buf     []byte // the input from off
	off     int64
}

// indexChunk is how much of the input is read at a time.
const indexChunk = 256 << 10

// indexUntil reads on until a descriptor for data starting at start has been
// found, or to the end of the input if start is negative or there is none.
func (s *scanner) indexUntil(start int64) error {
	x := &s.descriptors
	total := s.r.src.Size
	if x.byStart == nil {
		x.byStart = map[int64][]descriptor{}
	}
	// A descriptor and what came before one without a signature.
	const behind, ahead = 28, 24
	for x.next <= total {
		if start >= 0 && len(x.byStart[start]) > 0 {
			return nil
		}
		if hi := x.off + int64(len(x.buf)); x.buf == nil || x.next < x.off || x.next+ahead >= hi && hi < total {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			x.off = max(0, x.next-behind)
			want := int(min(indexChunk, total-x.off))
			x.buf = slices.Grow(x.buf[:0], want)[:want]
			if err := s.r.src.ReadFull(x.buf, x.off, "archive data"); err != nil {
				x.buf = nil
				return err
			}
		}
		i := int(x.next - x.off)
		if x.next < total {
			// Go to the next position that could start a record.
			stop := len(x.buf)
			if x.off+int64(stop) < total {
				stop -= ahead
			}
			j := bytes.IndexByte(x.buf[i:stop], 'P')
			if j < 0 {
				j = stop - i
			}
			s.steps += int64(j) + 1
			x.next += int64(j)
			if i += j; i == stop {
				continue
			}
		}
		s.index(x.buf, i)
		x.next++
	}
	return nil
}

// index files the descriptors that b[i:] starts or follows.
func (s *scanner) index(b []byte, i int) {
	x := &s.descriptors
	at := x.off + int64(i)
	var sig uint32
	if len(b)-i >= 4 {
		sig = le32(b[i:])
	}
	// add files a descriptor whose three fields start at d.
	add := func(d []byte, width int, signed bool) {
		var csize, size uint64
		if width == 8 {
			csize, size = le64(d[4:]), le64(d[12:])
		} else {
			csize, size = uint64(le32(d[4:])), uint64(le32(d[8:]))
		}
		// fields is where the data ends and the descriptor starts.
		end, fields := at, at-int64(4+2*width)
		if signed {
			end, fields = at+int64(8+2*width), at
		}
		if csize > uint64(fields) {
			return
		}
		// With the signature in front it is a signed one, which says that the
		// data is four bytes earlier.
		if !signed && csize >= 4 {
			if k := i - (4 + 2*width) - 4; k >= 0 && le32(b[k:]) == sigDescriptor {
				return
			}
		}
		start := fields - int64(csize)
		x.byStart[start] = append(x.byStart[start], descriptor{at, end, le32(d), size, width, signed})
	}
	for _, w := range [...]int{4, 8} {
		if sig == sigDescriptor {
			if len(b)-i >= 8+2*w {
				add(b[i+4:], w, true)
			}
		} else if n := 4 + 2*w; i >= n && (at == s.r.src.Size || isHeaderSignature(sig)) {
			add(b[i-n:], w, false)
		}
	}
}

// descriptorEnd looks for the data descriptor that ends the data starting at
// data: the first whose compressed size is the distance to it. With a signature
// it stands alone; without one it must be followed by a record or the end of the
// input.
func (s *scanner) descriptorEnd(data int64, zip64 bool) (end int64, crc uint32, csize, size uint64, ok bool, err error) {
	if err := s.indexUntil(data); err != nil {
		return 0, 0, 0, 0, false, err
	}
	list := s.descriptors.byStart[data]
	if len(list) == 0 {
		return 0, 0, 0, 0, false, nil
	}
	d := list[0]
	// Both widths may read right at one place.
	if zip64 && len(list) > 1 && list[1].at == d.at && list[1].width == 8 {
		d = list[1]
	}
	fields := d.at // where the data ends
	if !d.signed {
		fields -= int64(4 + 2*d.width)
	}
	return d.end, d.crc, uint64(fields - data), d.size, true, nil
}
