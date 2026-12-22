package bzip2core

import "errors"

// MoveToFront is a list of byte values ordered by last use. The zero value is
// an empty list.
type MoveToFront struct {
	list [256]byte
	n    int
}

// Reset sets the list to values, at most 256 of them, in order. They should be
// distinct.
func (m *MoveToFront) Reset(values []byte) error {
	if len(values) > len(m.list) {
		return errors.New("bzip2core: a list of at most 256 values")
	}
	m.n = copy(m.list[:], values)
	return nil
}

// Len returns the number of values in the list.
func (m *MoveToFront) Len() int { return m.n }

// Front returns the value used last, or 0 for an empty list.
func (m *MoveToFront) Front() byte { return m.list[0] }

// Encode returns the place of b and moves it to the front. A value that is not
// in the list is an error.
func (m *MoveToFront) Encode(b byte) (int, error) {
	for i, v := range m.list[:m.n] {
		if v == b {
			copy(m.list[1:i+1], m.list[:i])
			m.list[0] = b
			return i, nil
		}
	}
	return 0, errors.New("bzip2core: a value that is not in the list")
}

// Decode returns the value at place i and moves it to the front. A place past
// the end of the list is an error.
func (m *MoveToFront) Decode(i int) (byte, error) {
	if uint(i) >= uint(m.n) || uint(i) >= uint(len(m.list)) {
		return 0, errPlace
	}
	b := m.list[i]
	for ; i > 0; i-- {
		m.list[i] = m.list[i-1]
	}
	m.list[0] = b
	return b, nil
}

var errPlace = errors.New("bzip2core: a place past the end of the list")

// toFront moves b, which is in the list but not at its front, there, and
// returns the place it had. It shifts and searches in one pass.
func (m *MoveToFront) toFront(b byte) int {
	moved := m.list[0]
	m.list[0] = b
	j := 1
	for ; j < len(m.list); j++ {
		t := m.list[j]
		m.list[j] = moved
		if t == b {
			break
		}
		moved = t
	}
	return j
}
