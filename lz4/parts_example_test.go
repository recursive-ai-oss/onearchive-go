package lz4_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"recursiveai.org/go/onearchive/lz4"
)

// Blocks of a stream, each of which may refer to the last 64 KiB before it,
// over a window that does not grow beyond that.
func ExampleBlockEncoder_AppendWindow() {
	e, err := lz4.NewBlockEncoder(9)
	if err != nil {
		panic(err)
	}
	var window, history, plain []byte
	for range 3 {
		if drop := len(window) - 65536; drop > 0 {
			window = window[:copy(window, window[drop:])]
			e.Rebase(drop)
		}
		start := len(window)
		window = append(window, "the same message again and again\n"...)
		block, err := e.AppendWindow(nil, window, start)
		if err != nil {
			panic(err)
		}
		// The reader supplies what came before as the dictionary.
		history = plain[max(0, len(plain)-65536):]
		plain, err = lz4.DecompressBlock(plain, block, lz4.WithDictionary(lz4.NewDictionary(history, 0)))
		if err != nil {
			panic(err)
		}
		fmt.Println(len(window)-start, len(block) < 12)
	}
	// Output:
	// 33 false
	// 33 true
	// 33 true
}

// A block written from matches of the caller's own choosing.
func ExampleAppendSequence() {
	// "abc", then 9 bytes copied from 3 back, then the literals that must
	// end a block.
	block, err := lz4.AppendSequence(nil, []byte("abc"), 3, 9)
	if err != nil {
		panic(err)
	}
	block = lz4.AppendLastLiterals(block, []byte("xyzxyz"))
	plain, err := lz4.DecompressBlock(nil, block)
	fmt.Printf("%d %s %v\n", lz4.SequenceSize(3, 9), plain, err)
	// Output: 6 abcabcabcabcxyzxyz <nil>
}

// window runs steps of compressing, dropping and forgetting, and checks that
// each block decodes with the history it was made with.
func window(t *testing.T, e *lz4.BlockEncoder, dict, data, steps []byte) {
	var win []byte
	for _, s := range steps {
		n := int(s>>3) * 97
		switch s & 7 {
		case 0:
			e.Reset()
			win = win[:0]
		case 1:
			n = min(n*8, len(win))
			if err := e.Rebase(n); err != nil {
				// The window was not seen: nothing to rebase.
				win = win[:0]
				e.Reset()
				continue
			}
			win = win[:copy(win, win[n:])]
		case 2:
			win = win[:0] // forgotten without telling the encoder
		case 3:
			win = win[:len(win)/2] // and dropped from the wrong end
		default:
			at := int(s) * 911 % len(data)
			piece := data[at:min(at+n*4, len(data))]
			start := len(win)
			win = append(win, piece...)
			block, err := e.AppendWindow(nil, win, start)
			if err != nil {
				t.Fatal(err)
			}
			history := win[max(0, start-65536):start]
			if start == 0 {
				history = dict
			}
			got, err := lz4.DecompressBlock(nil, block, lz4.WithDictionary(lz4.NewDictionary(history, 0)))
			if err != nil || !bytes.Equal(got, piece) {
				t.Fatal("block does not decode", err, start, len(piece))
			}
		}
	}
}

func FuzzAppendWindow(f *testing.F) {
	r := rand.NewChaCha8([32]byte{})
	steps := make([]byte, 200)
	r.Read(steps)
	for _, level := range []int{-20, 1, 4, 12} {
		f.Add(level, []byte("a window of words, a window of words"), steps)
	}
	f.Fuzz(func(t *testing.T, level int, seed, steps []byte) {
		if len(seed) == 0 || len(steps) > 300 {
			return
		}
		data := bytes.Repeat(seed, 1+90000/len(seed))
		for i := 0; i < len(data); i += 251 {
			data[i] ^= byte(i >> 8)
		}
		dict := data[1000:3000]
		opt := lz4.WithWriterDictionary(lz4.NewDictionary(dict, 0))
		e, err := lz4.NewBlockEncoder(level, opt)
		if err != nil {
			if e, err = lz4.NewFastBlockEncoder(1+int(uint(level)%9), 8+int(uint(level)%13), int(uint(level)%5), opt); err != nil {
				t.Fatal(err)
			}
		}
		window(t, e, dict, data, steps)
	})
}

func TestFastBlockEncoder(t *testing.T) {
	data := bytes.Repeat([]byte("some words that repeat, and some words that do not: 0123456789"), 3000)
	plain, _ := lz4.CompressBlock(nil, data, 1)
	e, err := lz4.NewFastBlockEncoder(1, lz4.DefaultHashLog, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Append(nil, data); !bytes.Equal(got, plain) {
		t.Error("not the blocks of level 1")
	}
	for _, p := range [][3]int{{0, 14, 0}, {65538, 14, 0}, {1, 7, 0}, {1, 21, 0}, {1, 14, -1}} {
		if _, err := lz4.NewFastBlockEncoder(p[0], p[1], p[2]); err == nil {
			t.Error("accepted", p)
		}
	}
}

// A table larger than the levels use, to find matches further apart.
func ExampleNewFastBlockEncoder() {
	e, err := lz4.NewFastBlockEncoder(1, lz4.MaxHashLog, 2)
	if err != nil {
		panic(err)
	}
	block, err := e.Append(nil, bytes.Repeat([]byte("fast "), 100))
	if err != nil {
		panic(err)
	}
	plain, err := lz4.DecompressBlock(nil, block)
	fmt.Println(len(plain), len(block) < 20, err)
	// Output: 500 true <nil>
}
