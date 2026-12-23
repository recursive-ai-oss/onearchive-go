package lz4

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// plainFast is the fast finder written one position at a time, with a table of
// positions in the window: what compressFast must produce however it arranges
// its reads.
type plainFast struct{ table [1 << fastLog]int }

func (f *plainFast) block(win []byte, i, accel int) []byte {
	index := func(p int) int {
		h := hashFast(binary.LittleEndian.Uint64(win[p:]), 64-fastLog)
		old := f.table[h] - 1
		f.table[h] = p + 1
		return old
	}
	var dst []byte
	anchor, lastStart := i, len(win)-matchMargin
	if len(win)-i >= minBlock {
		for tries := accel << skipLog; i <= lastStart; {
			m := index(i)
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
			i += n
			anchor, tries = i, accel<<skipLog
			if i <= lastStart {
				index(i - 2)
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
		e, err := NewFastBlockEncoder(accel, DefaultHashLog, 0)
		if err != nil {
			t.Fatal(err)
		}
		// One or a few blocks of a window, each seeing those before it.
		var plain plainFast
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
				plain = plainFast{}
			}
		}
	}
}
