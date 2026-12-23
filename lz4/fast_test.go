package lz4

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// plainFast is the fast finder written one position at a time, with a table of
// positions in the window: what compressFast must produce however it arranges
// its reads and whatever its table holds.
type plainFast struct {
	log, stride int
	table       []int // position+1, 0 for none
}

func newPlainFast(log, stride int) plainFast {
	return plainFast{log, stride, make([]int, 1<<log)}
}

func (f *plainFast) index(win []byte, p int) int {
	h := hashFast(binary.LittleEndian.Uint64(win[p:]), uint8(64-f.log))
	old := f.table[h] - 1
	f.table[h] = p + 1
	return old
}

func (f *plainFast) block(win []byte, i, accel int) []byte {
	var dst []byte
	anchor, lastStart := i, len(win)-matchMargin
	if len(win)-i >= minBlock {
		for tries := accel << skipLog; i <= lastStart; {
			m := f.index(win, i)
			if m < 0 || i-m > maxOffset || !bytes.Equal(win[m:m+minMatch], win[i:i+minMatch]) {
				i += tries >> skipLog
				tries++
				continue
			}
			for i > anchor && m > 0 && win[i-1] == win[m-1] {
				i, m = i-1, m-1
			}
			n := minMatch
			for i+n < len(win)-lastLiterals && win[i+n] == win[m+n] {
				n++
			}
			dst = appendSequence(dst, win[anchor:i], i-m, n)
			if f.stride > 0 {
				for p := i + f.stride; p < min(i+n-2, lastStart+1); p += f.stride {
					f.index(win, p)
				}
			}
			i += n
			anchor, tries = i, accel<<skipLog
			if i <= lastStart {
				f.index(win, i-2)
			}
		}
	}
	return appendLastLiterals(dst, win[anchor:])
}

func TestFastFinder(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	for n := range 3000 {
		// Pieces copied from earlier ones at every distance, among noise, so
		// that matches follow each other closely and after long gaps.
		var data []byte
		letters := []int{2, 16, 256}[r.IntN(3)]
		for size := r.IntN([]int{20, 80, 3000, 200000}[r.IntN(4)] + 1); len(data) < size; {
			if len(data) > 0 && r.IntN(2) == 0 {
				from := len(data) - 1 - r.IntN(min(len(data), []int{8, 300, 70000}[r.IntN(3)]))
				for k := range 3 + r.IntN(40) {
					data = append(data, data[from+k])
				}
				continue
			}
			for range r.IntN([]int{4, 30, 5000}[r.IntN(3)]) + 1 {
				data = append(data, byte(r.IntN(letters)))
			}
		}
		accel := []int{1, 1, 2, 9, 100, MaxAcceleration}[r.IntN(6)]
		log := []int{DefaultHashLog, DefaultHashLog, MinHashLog, 17}[r.IntN(4)]
		stride := []int{0, 0, 1, 3, 20}[r.IntN(5)]
		e, err := NewFastBlockEncoder(accel, log, stride)
		if err != nil {
			t.Fatal(err)
		}
		// One or a few blocks of a window, each seeing those before it.
		plain := newPlainFast(log, stride)
		for start := 0; ; {
			end := len(data)
			if r.IntN(3) == 0 {
				end = start + r.IntN(end-start+1)
			}
			got, err := e.AppendWindow(nil, data[:end], start)
			if err != nil {
				t.Fatal(err)
			}
			if want := plain.block(data[:end], start, accel); !bytes.Equal(got, want) {
				t.Fatalf("case %d, acceleration %d, window %d from %d: %d bytes, want %d", n, accel, end, start, len(got), len(want))
			}
			if start = end; start == len(data) {
				break
			}
			if start == 0 {
				plain = newPlainFast(log, stride)
			}
		}
	}
}

// A dictionary stands in the window before the block, with every position that
// has 8 bytes in the table.
func TestFastFinderDictionary(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 10))
	for n := range 300 {
		data := make([]byte, 20+r.IntN(5000))
		for k := range data {
			data[k] = byte(r.IntN(4))
		}
		cut := 8 + r.IntN(len(data)-8)
		d := NewDictionary(data[:cut], 0)
		log := []int{DefaultHashLog, 10}[r.IntN(2)]
		e, err := NewFastBlockEncoder(1, log, 0, WithWriterDictionary(d))
		if err != nil {
			t.Fatal(err)
		}
		// The second block shows that the first left nothing behind.
		for range 2 {
			got, err := e.Append(nil, data[cut:])
			if err != nil {
				t.Fatal(err)
			}
			plain := newPlainFast(log, 0)
			for p := 0; p+8 <= cut; p++ {
				plain.index(data, p)
			}
			if want := plain.block(data, cut, 1); !bytes.Equal(got, want) {
				t.Fatalf("case %d, dictionary of %d, %d bytes: %d bytes of block, want %d", n, cut, len(data)-cut, len(got), len(want))
			}
		}
	}
}
