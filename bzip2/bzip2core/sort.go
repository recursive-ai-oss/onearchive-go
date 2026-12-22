package bzip2core

import (
	"errors"
	"math/bits"
	"slices"
)

// MaxSortSize is the largest block a BlockSorter and Inverse take. The format
// holds no more than MaxBlockSize.
const MaxSortSize = 1 << 24

// The writer sorts the rotations of a block, rotations that are equal going by
// their position. Only the block's shortest period P needs sorting (every copy
// of P gives the same rotations), and the least rotation of P is a Lyndon word,
// whose suffixes sort in the same order as its rotations. So the block is
// rotated to its least rotation and one period of that is suffix sorted by
// induced sorting (Nong, Zhang and Chan), in time linear in its length whatever
// the block holds.

// BlockSorter computes the Burrows-Wheeler transform of blocks and keeps the
// memory of the sort between them. The zero value is ready.
type BlockSorter struct {
	doubled []byte // the block twice, so that any rotation is a slice of it
	sa      []int32
	levels  []*saisLevel
}

type saisLevel struct {
	count, next []int32
	lms         []uint64 // bit p set: position p is leftmost S-type
}

// Sort writes the last column of the sorted rotations of block to column and
// returns the row holding the block itself. Rotations that are equal go by
// their position. column must be as long as block and must not overlap it; the
// block must have from 1 to MaxSortSize bytes. The time is linear in the length
// of the block whatever it holds.
func (s *BlockSorter) Sort(column, block []byte) (origin int, err error) {
	n := len(block)
	if n == 0 || n > MaxSortSize || len(column) != n {
		return 0, errors.New("bzip2core: the block must have 1 to 1<<24 bytes and the column the same")
	}
	s.doubled = append(append(slices.Grow(s.doubled[:0], 2*n), block...), block...)
	least := leastRotation(s.doubled, n)
	rotated := s.doubled[least : least+n]
	p := period(rotated)
	rotated = rotated[:p]
	s.sa = slices.Grow(s.sa[:0], p)[:p]
	suffixSort(s, rotated, s.sa, 256, 0)

	copies := n / p
	want := int32((p - least%p) % p) // where position 0 of the block went
	for row, x := range s.sa {
		before := int(x) - 1
		if before < 0 {
			before = p - 1
		}
		c := rotated[before]
		same := column[row*copies : (row+1)*copies]
		for i := range same {
			same[i] = c
		}
		if x == want {
			origin = row * copies
		}
	}
	return origin, nil
}

// leastRotation returns where the least rotation of the first n bytes of
// doubled starts.
func leastRotation(doubled []byte, n int) int {
	i, j, k := 0, 1, 0
	for i < n && j < n && k < n {
		a, b := doubled[i+k], doubled[j+k]
		if a == b {
			k++
			continue
		}
		// Every start up to the mismatch on the larger side loses as well.
		if a > b {
			i += k + 1
		} else {
			j += k + 1
		}
		if i == j {
			j++
		}
		k = 0
	}
	return min(i, j)
}

// period returns the shortest period of a least rotation, which is the length
// of the Lyndon word it repeats.
func period(s []byte) int {
	p := 1
	for i := 1; i < len(s); i++ {
		if s[i] != s[i-p] {
			p = i + 1
		}
	}
	if len(s)%p != 0 {
		return len(s)
	}
	return p
}

// suffixSort fills sa with the positions of t in the order of the suffixes
// starting there, a suffix that is a prefix of another coming first. The
// symbols of t are below k. Each level of recursion halves the length at least.
func suffixSort[S byte | int32](s *BlockSorter, t []S, sa []int32, k, depth int) {
	n := len(t)
	if depth == len(s.levels) {
		s.levels = append(s.levels, new(saisLevel))
	}
	l := s.levels[depth]
	l.count = slices.Grow(l.count[:0], k)[:k]
	l.next = slices.Grow(l.next[:0], k)[:k]
	l.lms = slices.Grow(l.lms[:0], (n+63)/64)[:(n+63)/64]
	clear(l.count)
	clear(l.lms)
	for _, c := range t {
		l.count[c]++
	}
	// A suffix is S-type if it is below the one after it, else L-type; the last
	// is L-type, being above the empty suffix.
	m := 0
	isS := false
	for i := n - 2; i >= 0; i-- {
		s := t[i] < t[i+1] || t[i] == t[i+1] && isS
		if isS && !s {
			l.lms[(i+1)/64] |= 1 << ((i + 1) % 64)
			m++
		}
		isS = s
	}

	// Sort the LMS substrings by inducing from their first symbols.
	clear(sa)
	l.tails()
	for w, word := range l.lms {
		for ; word != 0; word &= word - 1 {
			p := 64*w + bits.TrailingZeros64(word)
			c := t[p]
			l.next[c]--
			sa[l.next[c]] = int32(p)
		}
	}
	induce(l, t, sa)
	if m == 0 {
		return
	}

	// Name the substrings in order: equal ones share a name.
	sorted := 0
	for _, x := range sa {
		if l.lms[x/64]&(1<<(x%64)) != 0 {
			sa[sorted] = x
			sorted++
		}
	}
	// names is indexed by position/2: LMS positions are at least 2 apart. It
	// holds each substring's length first; the one that runs to the end of t
	// keeps 0 and equals no other.
	names := sa[m:]
	clear(names)
	last := -1
	for w, word := range l.lms {
		for ; word != 0; word &= word - 1 {
			p := 64*w + bits.TrailingZeros64(word)
			if last >= 0 {
				names[last/2] = int32(p - last + 1)
			}
			last = p
		}
	}
	name, prev, prevLength := int32(0), 0, int32(0)
	for _, x := range sa[:m] {
		p := int(x)
		length := names[p/2]
		if length == 0 || length != prevLength || !slices.Equal(t[p:p+int(length)], t[prev:prev+int(length)]) {
			name++
			prev, prevLength = p, length
		}
		names[p/2] = name
	}

	// Sort the LMS suffixes: through the string of names if any repeats.
	reduced := sa[n-m:]
	j := n - 1
	for i := n - 1; i >= m; i-- {
		if sa[i] != 0 {
			sa[j] = sa[i] - 1
			j--
		}
	}
	order := sa[:m]
	if int(name) < m {
		suffixSort(s, reduced, order, int(name), depth+1)
	} else {
		for i, x := range reduced {
			order[x] = int32(i)
		}
	}
	i := 0
	for w, word := range l.lms {
		for ; word != 0; word &= word - 1 {
			reduced[i] = int32(64*w + bits.TrailingZeros64(word))
			i++
		}
	}
	for i, x := range order {
		order[i] = reduced[x]
	}

	// Induce the whole order from the sorted LMS suffixes.
	clear(sa[m:])
	l.tails()
	for i := m - 1; i >= 0; i-- {
		p := sa[i]
		sa[i] = 0
		c := t[p]
		l.next[c]--
		sa[l.next[c]] = p
	}
	induce(l, t, sa)
}

// tails points next at the end of each bucket.
func (l *saisLevel) tails() {
	var sum int32
	for c, n := range l.count {
		sum += n
		l.next[c] = sum
	}
}

// induce places the L-type suffixes, left to right from the fronts of the
// buckets, and then the S-type ones, right to left from their ends. Zero in sa
// stands for an empty place as well as for position 0: neither induces anything.
func induce[S byte | int32](l *saisLevel, t []S, sa []int32) {
	var sum int32
	for c, n := range l.count {
		l.next[c] = sum
		sum += n
	}
	next := l.next
	last := len(t) - 1
	sa[next[t[last]]] = int32(last)
	next[t[last]]++
	for i := 0; i < len(sa); i++ {
		if x := int(sa[i]); x > 0 {
			// Before an LMS or L-type suffix, the one before is L-type if its
			// first symbol is not smaller.
			if c := t[x-1]; c >= t[x] {
				sa[next[c]] = int32(x - 1)
				next[c]++
			}
		}
	}
	l.tails()
	for i := len(sa) - 1; i >= 0; i-- {
		if x := int(sa[i]); x > 0 {
			// x is S-type if it lies in the filled end of its bucket.
			c, d := t[x-1], t[x]
			if c < d || c == d && int32(i) >= next[d] {
				next[c]--
				sa[next[c]] = int32(x - 1)
			}
		}
	}
}
