package cfb

import (
	"io"
	"slices"
	"sort"
)

// extent says where in the input the bytes of a stream from position pos on
// are, up to the next extent's pos.
type extent struct {
	pos, off int64
}

// stream is the content of one stream as runs of contiguous input. It is not
// changed once built, so reads of it may run concurrently.
type stream struct {
	r       *Reader
	size    int64
	extents []extent
}

// data maps a stream's chain to the input. The chain was checked when the
// Reader was made and the tables do not change, so nothing can fail here.
func (e *Entry) data() *stream {
	r := e.r
	s := &stream{r: r}
	if e.typ != TypeStream || e.size == 0 {
		return s
	}
	s.size = e.size
	mini := e.mini
	unit, table := r.sectorSize, r.fat
	if mini {
		unit, table = miniSectorSize, r.miniFAT
	}
	sector := e.first
	var next int64 = -1 // the input offset that would extend the last run
	for pos := int64(0); pos < e.size; pos += unit {
		var off int64
		if mini {
			m := int64(sector) * miniSectorSize
			off = r.offset(r.miniStream[m/r.sectorSize]) + m%r.sectorSize
		} else {
			off = r.offset(sector)
		}
		if off != next {
			s.extents = append(s.extents, extent{pos, off})
		}
		next = off + unit
		// Recovery may end a chain in a sector the FAT no longer covers.
		if int64(sector) < int64(len(table)) {
			sector = table[sector]
		}
	}
	s.extents = slices.Clip(s.extents)
	return s
}

// ReadAt implements io.ReaderAt over the stream's content.
func (s *stream) ReadAt(p []byte, off int64) (n int, err error) {
	if off < 0 || off >= s.size {
		return 0, io.EOF
	}
	i := sort.Search(len(s.extents), func(i int) bool { return s.extents[i].pos > off }) - 1
	for n < len(p) && off < s.size {
		x := s.extents[i]
		end := s.size
		if i+1 < len(s.extents) {
			end = s.extents[i+1].pos
		}
		k := int(min(int64(len(p)-n), end-off))
		if err := s.r.src.ReadFull(p[n:n+k], x.off+(off-x.pos), "stream data"); err != nil {
			return n, err
		}
		n += k
		off += int64(k)
		i++
	}
	if n < len(p) {
		err = io.EOF
	}
	return n, err
}
