package lzmacore_test

import (
	"bytes"
	"fmt"
	"log"
	"math"

	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
)

// An LZMA2 compressor that cuts its chunks every 4 KiB, so that a reader can
// show progress, and stores a chunk that did not get smaller.
func Example() {
	data := bytes.Repeat([]byte("chunks of our own choosing. "), 2000)

	enc, err := lzmacore.NewEncoder(lzmacore.Config{DictionarySize: 1 << 16, LC: 3, PB: 2})
	if err != nil {
		log.Fatal(err)
	}
	var out []byte
	chunks, reset := 0, byte(0xE0) // the first chunk resets everything
	for rest := data; len(rest) > 0 || enc.Buffered() > 0; {
		rest = rest[enc.Fill(rest):]
		rc := enc.Range()
		rc.Reset(rc.Bytes()[:0])
		n := enc.Encode(len(rest) == 0, 4096, 1<<16)
		rc.Flush()
		if packed := rc.Bytes(); len(packed) < n {
			out = append(out, reset|byte((n-1)>>16), byte((n-1)>>8), byte(n-1),
				byte((len(packed)-1)>>8), byte(len(packed)-1))
			if reset >= 0xC0 {
				out = append(out, (2*5+0)*9+3) // pb, lp, lc
			}
			out = append(out, packed...)
			reset = 0x80
		} else {
			// (A first chunk that is stored would need control byte 1; this
			// data does not come to that.) The decoder has not seen the state
			// these symbols left, so both sides start the model over.
			out = append(out, 2, byte((n-1)>>8), byte(n-1))
			out = append(out, enc.Coded(n)...)
			enc.ResetState()
			reset = 0xA0
		}
		chunks++
	}
	out = append(out, 0) // the end of the chunks

	back, err := lzma.DecompressLZMA2(nil, out, lzma.DictionaryProperty(1<<16))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(chunks, "chunks,", len(out) < len(data)/20, bytes.Equal(back, data))
	// Output: 14 chunks, true true
}

// Bits coded with probabilities that adapt: a text of one bit a character.
func ExampleRangeEncoder() {
	bits := "0000000100000000000000010000000000000000"

	enc := lzmacore.NewRangeEncoder(nil)
	p := uint16(lzmacore.ProbInit)
	for _, c := range bits {
		enc.Bit(&p, uint32(c-'0'))
	}
	enc.Flush()

	dec, err := lzmacore.NewRangeDecoder(enc.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	p = lzmacore.ProbInit
	var back []byte
	for range bits {
		b, err := dec.Bit(&p)
		if err != nil {
			log.Fatal(err)
		}
		back = append(back, '0'+byte(b))
	}
	fmt.Println(len(enc.Bytes()), "bytes", string(back) == bits, dec.Finished())
	// Output: 8 bytes true true
}

// The symbols of a bare LZMA stream, decoded into one slice.
func ExampleDecoder() {
	packed, props, err := lzma.CompressRaw(nil, []byte("to be or not to be, to be sure"), 6)
	if err != nil {
		log.Fatal(err)
	}

	var d lzmacore.Decoder
	d.Reset(props.DictionarySize)
	if err := d.SetProperties(props.LC, props.LP, props.PB); err != nil {
		log.Fatal(err)
	}
	if err := d.StartRange(packed); err != nil {
		log.Fatal(err)
	}
	d.SetSize(30)
	d.SetOutput(nil, len(packed))
	for src := packed[5:]; ; {
		_, used, status := d.Decode(src, true, math.MaxInt)
		src = src[used:]
		if status != lzmacore.StatusMore {
			fmt.Printf("%v: %s\n", status, d.Output())
			return
		}
	}
	// Output: end: to be or not to be, to be sure
}

func ExampleHashChain() {
	data := []byte("abcde abcd abcde")
	var chain lzmacore.HashChain
	found, err := chain.Find(data, 11, -1, nil) // no depth limit
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range found {
		fmt.Println(m.Length, m.Distance)
	}
	// Output:
	// 2 5
	// 4 5
	// 5 11
}

func ExampleBinaryTree() {
	data := []byte("abcde abcd abcde")
	var tree lzmacore.BinaryTree
	var found []lzmacore.Match
	for pos := range len(data) {
		var err error
		if found, err = tree.Find(data, pos, -1, found[:0]); err != nil {
			log.Fatal(err)
		}
		if n := len(found); n > 0 && found[n-1].Length >= 4 {
			fmt.Println(pos, found[n-1].Length, found[n-1].Distance)
		}
	}
	// Output:
	// 6 4 6
	// 10 5 5
	// 11 5 11
	// 12 4 11
}
