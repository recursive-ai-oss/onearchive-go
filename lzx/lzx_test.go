package lzx_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/lzx"
)

// writer builds streams of one verbatim block per call with fixed trees: every
// main symbol of a 32 KiB window is 9 bits long and every length symbol 8 bits.
type writer struct {
	out     []byte
	acc     uint32
	n       uint
	started bool
	written bool // the trees have been sent once
}

func (w *writer) put(v uint32, count uint) {
	for i := int(count) - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | v>>i&1
		if w.n++; w.n == 16 {
			w.out = binary.LittleEndian.AppendUint16(w.out, uint16(w.acc))
			w.acc, w.n = 0, 0
		}
	}
}

func (w *writer) align() {
	if w.n > 0 {
		w.put(0, 16-w.n)
	}
}

func (w *writer) start(translation uint32) {
	if w.started {
		return
	}
	w.started = true
	if translation == 0 {
		w.put(0, 1)
		return
	}
	w.put(1, 1)
	w.put(translation, 32)
}

type match struct{ slot, footer, footerBits, length int }

// block writes a verbatim block of literals and matches that decodes to size bytes.
func (w *writer) block(size int, tokens ...any) {
	w.start(0)
	w.put(1, 3)
	w.put(uint32(size), 24)
	for _, part := range []struct{ symbols, length int }{{256, 9}, {240, 9}, {249, 8}} {
		for s := range 20 { // pretree: symbols 0 to 16 are 5 bits long
			if s <= 16 {
				w.put(5, 4)
			} else {
				w.put(0, 4)
			}
		}
		delta := (17 - part.length) % 17
		if w.written {
			delta = 0
		}
		for range part.symbols {
			w.put(uint32(delta), 5)
		}
	}
	w.written = true
	for _, t := range tokens {
		switch t := t.(type) {
		case string:
			for _, c := range []byte(t) {
				w.put(uint32(c), 9)
			}
		case match:
			header := min(t.length-2, 7)
			w.put(uint32(256+t.slot*8+header), 9)
			if header == 7 {
				w.put(uint32(t.length-9), 8)
			}
			w.put(uint32(t.footer), uint(t.footerBits))
		}
	}
}

// uncompressed returns a whole stream of one uncompressed block.
func uncompressed(translation uint32, data []byte) []byte {
	var w writer
	w.start(translation)
	w.put(3, 3)
	w.put(uint32(len(data)), 24)
	w.put(0, 16-w.n)
	for _, r := range []uint32{1, 1, 1} {
		w.out = binary.LittleEndian.AppendUint32(w.out, r)
	}
	w.out = append(w.out, data...)
	if len(data)&1 != 0 {
		w.out = append(w.out, 0)
	}
	return w.out
}

// sample is two frames of one stream: literals, a match at an explicit offset,
// its repetition and a long match.
func sample() (frames [][]byte, want []byte) {
	var w writer
	// Offset 6 has formatted offset 8: slot 6, two footer bits of 0.
	w.block(27, "abcdef", match{slot: 6, footerBits: 2, length: 6}, match{slot: 0, length: 12}, "xyz")
	w.align()
	first := bytes.Clone(w.out)
	w.block(10, match{slot: 0, length: 10})
	w.align()
	want = []byte("abcdefabcdefabcdefabcdefxyz")
	for range 10 {
		want = append(want, want[len(want)-6])
	}
	return [][]byte{first, w.out[len(first):]}, want
}

func TestDecompress(t *testing.T) {
	frames, want := sample()
	got, err := lzx.Decompress([]byte("> "), frames[0], 15, 27)
	if err != nil || string(got) != "> "+string(want[:27]) {
		t.Fatalf("%q, %v", got, err)
	}
	d, err := lzx.NewDecoder(15)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var out []byte
		for i, size := range []int{27, 10} {
			var used int
			// The decoder takes what the frame needs from all the input left.
			out, used, err = d.DecodeFrame(out, bytes.Join(frames[i:], nil), size)
			if err != nil || used != len(frames[i]) {
				t.Fatalf("frame %d: used %d, %v", i, used, err)
			}
		}
		if !bytes.Equal(out, want) || d.OutputOffset() != 37 || d.InputOffset() != int64(len(frames[0])+len(frames[1])) {
			t.Fatalf("%q, offsets %d and %d", out, d.InputOffset(), d.OutputOffset())
		}
		d.Reset()
	}
}

func TestUncompressedAcrossFrames(t *testing.T) {
	// An odd number of bytes, so that the second frame starts inside the block
	// and the padding byte ends it.
	data := bytes.Repeat([]byte("onearchive!"), 4000)[:40001]
	stream := uncompressed(0, data)
	got, err := lzx.Decompress(nil, stream, 16, len(data))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	d, _ := lzx.NewDecoder(15)
	first := len(stream) - (len(data) - lzx.FrameSize) - 1
	out, used, err := d.DecodeFrame(nil, stream[:first], lzx.FrameSize)
	if err != nil || used != first {
		t.Fatalf("used %d of %d, %v", used, first, err)
	}
	// The padding byte may be missing from the frame that ends the block.
	out, _, err = d.DecodeFrame(out, stream[first:len(stream)-1], len(data)-lzx.FrameSize)
	if err != nil || !bytes.Equal(out, data) {
		t.Fatalf("%d bytes, %v", len(out), err)
	}
}

func TestCallTranslation(t *testing.T) {
	// A call at position 4 whose stored operand is the absolute target 100.
	data := []byte("1234\xe8\x64\x00\x00\x00 and some more text")
	want := bytes.Clone(data)
	want[5] = 96
	got, err := lzx.Decompress(nil, uncompressed(1000, data), 15, len(data))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%x, %v", got, err)
	}
	for _, offset := range []int64{1 << 30, -1} {
		frame := bytes.Clone(data)
		lzx.UndoCallTranslation(frame, offset, 1000)
		if !bytes.Equal(frame, data) {
			t.Errorf("translated at offset %d", offset)
		}
	}
}

func TestErrors(t *testing.T) {
	frames, _ := sample()
	for name, block := range map[string]func(w *writer){
		"match before the start":  func(w *writer) { w.block(4, match{slot: 0, length: 4}) },
		"match past the block":    func(w *writer) { w.block(5, "ab", match{slot: 0, length: 4}) },
		"match past the frame":    func(w *writer) { w.block(100, "ab", match{slot: 0, length: 40}) },
		"offset beyond the bytes": func(w *writer) { w.block(8, "abcd", match{slot: 6, footerBits: 2, length: 4}) },
		"block type 0":            func(w *writer) { w.put(0, 32) },
	} {
		var w writer
		w.start(0)
		block(&w)
		w.align()
		if _, err := lzx.Decompress(nil, w.out, 15, 8); !errors.Is(err, lzx.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for keep := range frames[0] {
		if _, err := lzx.Decompress(nil, frames[0][:keep], 15, 27); !errors.Is(err, lzx.ErrFormat) {
			t.Errorf("cut to %d bytes: %v", keep, err)
		}
	}
	if _, err := lzx.Decompress(nil, frames[0][:40], 15, 27); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated: %v", err)
	}

	d, _ := lzx.NewDecoder(15)
	_, _, err := d.DecodeFrame(nil, frames[0][:40], 27)
	if _, _, again := d.DecodeFrame(nil, frames[0], 27); err == nil || again != err {
		t.Errorf("after %v: %v", err, again)
	}
	d.Reset()
	if _, _, err := d.DecodeFrame(nil, frames[0], 27); err != nil {
		t.Errorf("after Reset: %v", err)
	}

	for _, bits := range []int{0, 14, 22} {
		if _, err := lzx.NewDecoder(bits); err == nil {
			t.Errorf("window bits %d accepted", bits)
		}
	}
	if _, err := lzx.Decompress(nil, nil, 15, -1); err == nil {
		t.Error("negative size accepted")
	}
	if _, _, err := d.DecodeFrame(nil, nil, lzx.FrameSize+1); err == nil {
		t.Error("oversized frame accepted")
	}
}

func TestLimits(t *testing.T) {
	frames, _ := sample()
	for name, limits := range map[string]lzx.Limits{
		"MaxTotalSize":  {MaxTotalSize: 26},
		"MaxWindowSize": {MaxWindowSize: 1 << 14},
		"MaxMemory":     {MaxMemory: 1 << 14},
	} {
		_, err := lzx.Decompress(nil, frames[0], 15, 27, lzx.WithLimits(limits))
		var limit *lzx.LimitError
		if !errors.As(err, &limit) || limit.Limit != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, _ := lzx.NewDecoder(15, lzx.WithLimits(lzx.Limits{MaxTotalSize: 36}))
	_, _, err := d.DecodeFrame(nil, frames[0], 27)
	_, _, second := d.DecodeFrame(nil, frames[1], 10)
	if err != nil || !errors.Is(second, lzx.ErrLimit) {
		t.Errorf("%v, then %v", err, second)
	}
	if _, err := lzx.Decompress(nil, nil, 15, 1<<30+1); !errors.Is(err, lzx.ErrLimit) {
		t.Errorf("default limit: %v", err)
	}
}

func FuzzDecompress(f *testing.F) {
	frames, _ := sample()
	f.Add(bytes.Join(frames, nil), uint32(37), uint8(0))
	f.Add(uncompressed(1000, []byte("1234\xe8\x64\x00\x00\x00 and some more")), uint32(23), uint8(1))
	f.Add(uncompressed(0, bytes.Repeat([]byte("x"), 33001)), uint32(33001), uint8(6))
	f.Fuzz(func(t *testing.T, data []byte, size uint32, bits uint8) {
		n, window := int(size%(1<<17)), 15+int(bits%7)
		whole, err := lzx.Decompress(nil, data, window, n)
		if err == nil && len(whole) != n {
			t.Fatalf("%d bytes, want %d", len(whole), n)
		}
		// Frame by frame decodes the same.
		d, _ := lzx.NewDecoder(window)
		var out []byte
		var ferr error
		for at := 0; at < n && ferr == nil; at = len(out) {
			var used int
			out, used, ferr = d.DecodeFrame(out, data, min(lzx.FrameSize, n-at))
			if ferr == nil {
				data = data[used:]
			}
		}
		if (err == nil) != (ferr == nil) || err == nil && !bytes.Equal(whole, out) {
			t.Fatalf("one call: %v; by frames: %v", err, ferr)
		}
	})
}

func TestDecodeAgainAfterError(t *testing.T) {
	frames, want := sample()
	d, err := lzx.NewDecoder(15)
	if err != nil {
		t.Fatal(err)
	}
	_, _, first := d.DecodeFrame(nil, frames[0][:3], 27)
	if first == nil {
		t.Fatal("a cut frame was decoded")
	}
	for range 2 {
		if out, used, err := d.DecodeFrame(nil, frames[0], 27); len(out) != 0 || used != 0 || err != first {
			t.Fatalf("%d bytes, used %d, %v", len(out), used, err)
		}
	}
	d.Reset()
	out, _, err := d.DecodeFrame(nil, frames[0], 27)
	if err != nil || !bytes.Equal(out, want[:27]) {
		t.Fatalf("after Reset: %q, %v", out, err)
	}
}
