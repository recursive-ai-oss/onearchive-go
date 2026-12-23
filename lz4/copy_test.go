package lz4

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"testing"
)

// randomBlock builds a block of random sequences and what it decodes to after
// the history.
func randomBlock(t *testing.T, r *rand.Rand, history []byte) (block, want []byte) {
	all := bytes.Clone(history)
	literals := func(n int) []byte {
		p := make([]byte, n)
		for i := range p {
			p[i] = byte(r.Uint32())
		}
		all = append(all, p...)
		return p
	}
	for range r.IntN(12) {
		lit := literals(r.IntN(24))
		if len(all) == 0 {
			lit = literals(1)
		}
		offset := 1 + r.IntN(min(len(all), []int{9, 20, 300}[r.IntN(3)]))
		length := minMatch + r.IntN([]int{15, 40, 600}[r.IntN(3)])
		var err error
		if block, err = AppendSequence(block, lit, offset, length); err != nil {
			t.Fatal(err)
		}
		for range length {
			all = append(all, all[len(all)-offset])
		}
	}
	block = AppendLastLiterals(block, literals(matchMargin+r.IntN(20)))
	return block, all[len(history):]
}

// Matches of every distance and length decode to the same bytes, however much
// room follows them and wherever the history is.
func TestDecodeBlockCopies(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 20000 {
		history := make([]byte, r.IntN(3)*r.IntN(40))
		for k := range history {
			history[k] = byte(r.Uint32())
		}
		block, want := randomBlock(t, r, history)
		extra := r.IntN(3) * r.IntN(40)
		di, dict := len(history), []byte(nil)
		if r.IntN(2) == 0 {
			di, dict = 0, history
		}
		dst := make([]byte, di+len(want)+extra)
		copy(dst, history[:di])
		end, pos, status := decodeBlock(dst, di, block, dict)
		if status != blockOK || !bytes.Equal(dst[di:end], want) || !bytes.Equal(dst[:di], history[:di]) {
			t.Fatalf("case %d: status %d at %d, %d bytes of %d", i, status, pos, end-di, len(want))
		}
		if _, _, status := decodeBlock(dst[:di+len(want)-1], di, block, dict); status != blockOverflow {
			t.Fatalf("case %d: short room gave status %d", i, status)
		}
	}
}

// The block does not depend on the room dst has, and what dst holds is kept.
func TestAppendCapacity(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	_, src := randomBlock(t, r, nil)
	for len(src) < 5000 {
		_, more := randomBlock(t, r, nil)
		src = append(src, more...)
	}
	for _, n := range []int{0, 12, 13, 17, 100, len(src)} {
		want, err := CompressBlock(nil, src[:n], 1)
		if err != nil {
			t.Fatal(err)
		}
		for room := range len(want) + 40 {
			dst := append(make([]byte, 0, 3+room), "abc"...)
			got, err := CompressBlock(dst, src[:n], 1)
			if err != nil || string(got[:3]) != "abc" || !bytes.Equal(got[3:], want) {
				t.Fatalf("%d bytes, room %d: %v", n, room, err)
			}
		}
		if back, err := DecompressBlock(nil, want); err != nil || !bytes.Equal(back, src[:n]) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

type limited struct {
	bytes.Buffer
	room int
	err  error
}

func (w *limited) Write(p []byte) (int, error) {
	n := min(len(p), w.room)
	w.room -= n
	w.Buffer.Write(p[:n])
	if n < len(p) {
		return n, w.err
	}
	return n, nil
}

func TestReaderWriteTo(t *testing.T) {
	src := bytes.Repeat([]byte("onearchive writes the window straight out. "), 8000)
	for _, linked := range []bool{false, true} {
		opts := []WriterOption{WithBlockSize(64 << 10)}
		if linked {
			opts = append(opts, WithLinkedBlocks())
		}
		frame, err := Compress(nil, src, 1, opts...)
		if err != nil {
			t.Fatal(err)
		}
		two := append(bytes.Clone(frame), frame...)

		z := NewReader(bytes.NewReader(two))
		var all bytes.Buffer
		n, err := z.WriteTo(&all)
		if err != nil || n != int64(2*len(src)) || n != z.OutputOffset() || all.Len() != 2*len(src) || !bytes.Equal(all.Bytes()[len(src):], src) {
			t.Fatalf("linked %v: %d bytes, %v", linked, n, err)
		}

		// One frame at a time, after a Read and over a failing writer.
		z = NewReader(bytes.NewReader(two), WithSingleFrame())
		head := make([]byte, 10)
		if _, err := io.ReadFull(z, head); err != nil {
			t.Fatal(err)
		}
		boom := errors.New("boom")
		for _, want := range []error{boom, io.ErrShortWrite} {
			w := &limited{room: 70000}
			if want == boom {
				w.err = boom
			}
			n, err := z.WriteTo(w)
			if !errors.Is(err, want) || n != 70000 {
				t.Fatalf("linked %v: %d bytes, %v, want %v", linked, n, err, want)
			}
			head = append(head, w.Bytes()...)
		}
		var rest bytes.Buffer
		if _, err := z.WriteTo(&rest); err != nil || !bytes.Equal(append(head, rest.Bytes()...), src) {
			t.Fatalf("linked %v: the first frame differs, %v", linked, err)
		}
		if err := z.Next(); err != nil {
			t.Fatal(err)
		}
		rest.Reset()
		if _, err := z.WriteTo(&rest); err != nil || !bytes.Equal(rest.Bytes(), src) {
			t.Fatalf("linked %v: the second frame differs, %v", linked, err)
		}

		// Damage is the same error as from Read.
		bad := frame[:len(frame)-2]
		_, readErr := io.ReadAll(struct{ io.Reader }{NewReader(bytes.NewReader(bad))})
		_, err = NewReader(bytes.NewReader(bad)).WriteTo(io.Discard)
		if !errors.Is(err, io.ErrUnexpectedEOF) || readErr == nil || err.Error() != readErr.Error() {
			t.Fatalf("linked %v: %v, Read gives %v", linked, err, readErr)
		}
	}
}
