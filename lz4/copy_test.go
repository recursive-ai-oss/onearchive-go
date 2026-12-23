package lz4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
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
		for k := di; k < len(dst); k++ {
			dst[k] = 0x5A
		}
		end, pos, status := decodeBlock(dst, di, block, dict)
		if status != blockOK || !bytes.Equal(dst[di:end], want) || !bytes.Equal(dst[:di], history[:di]) {
			t.Fatalf("case %d: status %d at %d, %d bytes of %d", i, status, pos, end-di, len(want))
		}
		if k := bytes.IndexFunc(dst[end:], func(c rune) bool { return c != 0x5A }); k >= 0 {
			t.Fatalf("case %d: byte %d beyond the output was written", i, k)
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

// Appending writes nothing into the caller's array beyond the result: a dst that
// is part of a larger buffer keeps the rest of it.
func TestNothingBeyondResult(t *testing.T) {
	noise := make([]byte, 200<<10)
	r := rand.New(rand.NewPCG(5, 6))
	for i := range noise {
		noise[i] = byte(r.Uint32())
	}
	var mixed []byte
	for len(mixed) < 200<<10 {
		_, p := randomBlock(t, r, nil)
		mixed = append(mixed, p...)
	}
	inputs := [][]byte{
		nil, []byte("a"), noise, mixed, mixed[:13], mixed[:70], mixed[:5000],
		bytes.Repeat([]byte("abcde"), 30000),
		// Matches near the end with few literals, and data that is stored.
		append(bytes.Repeat([]byte{7}, 9000), noise[:20]...),
		append(bytes.Clone(noise[:100000]), mixed[:3000]...),
	}
	const guard = 0xA5
	buf := make([]byte, 1<<20)
	// check appends to dst inside buf, with no more room than the whole of it,
	// and then with just the room the result needs and a few bytes on either
	// side.
	check := func(name string, app func(dst []byte) ([]byte, error)) []byte {
		t.Helper()
		want, err := app(nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, room := range []int{len(buf), len(want), len(want) + 1, len(want) + 17, len(want) + 40, max(len(want)-1, 0)} {
			for i := range buf {
				buf[i] = guard
			}
			got, err := app(buf[:0:min(room, len(buf))])
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%s, room %d: %v", name, room, err)
			}
			for i := len(want); i < len(buf); i++ {
				if buf[i] != guard {
					t.Fatalf("%s, room %d: byte %d beyond the result of %d was written", name, room, i, len(want))
				}
			}
		}
		return want
	}
	for k, src := range inputs {
		for _, level := range []int{-8, 1, 3, 10} {
			for _, opts := range [][]WriterOption{
				nil,
				{WithBlockSize(64 << 10), WithLinkedBlocks(), WithBlockChecksum()},
				{WithBlockSize(64 << 10), WithoutContentSize(), WithoutContentChecksum()},
			} {
				frame := check(fmt.Sprintf("Compress %d level %d", k, level), func(dst []byte) ([]byte, error) {
					return Compress(dst, src, level, opts...)
				})
				check(fmt.Sprintf("Decompress %d level %d", k, level), func(dst []byte) ([]byte, error) {
					return Decompress(dst, frame)
				})
			}
			block := check(fmt.Sprintf("CompressBlock %d level %d", k, level), func(dst []byte) ([]byte, error) {
				return CompressBlock(dst, src, level)
			})
			check(fmt.Sprintf("DecompressBlock %d level %d", k, level), func(dst []byte) ([]byte, error) {
				return DecompressBlock(dst, block)
			})
			prefixed := check(fmt.Sprintf("CompressPrefixedBlock %d level %d", k, level), func(dst []byte) ([]byte, error) {
				return CompressPrefixedBlock(dst, src, level)
			})
			check(fmt.Sprintf("DecompressPrefixedBlock %d level %d", k, level), func(dst []byte) ([]byte, error) {
				return DecompressPrefixedBlock(dst, prefixed)
			})
		}
	}
	// A legacy frame: the magic number, then blocks with their sizes.
	for k, src := range inputs[1:] {
		block, err := CompressBlock(nil, src, 1)
		if err != nil {
			t.Fatal(err)
		}
		frame := binary.LittleEndian.AppendUint32(nil, legacyMagic)
		frame = append(binary.LittleEndian.AppendUint32(frame, uint32(len(block))), block...)
		check(fmt.Sprintf("legacy %d", k+1), func(dst []byte) ([]byte, error) {
			return Decompress(dst, frame)
		})
	}
}
