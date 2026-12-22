package ppmd_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"

	"recursiveai.org/go/onearchive/ppmd"
)

// A format of its own: a byte of flags between PPMd symbols decides nothing
// about the model, which carries on across records.
func ExampleSymbolEncoder() {
	p := ppmd.Params{Variant: ppmd.VariantH, Order: 4, Memory: 1 << 16}
	e, err := ppmd.NewSymbolEncoder(p)
	if err != nil {
		panic(err)
	}
	// Each record is its length and its bytes, all of them symbols.
	for _, record := range []string{"first", "second"} {
		e.WriteByte(byte(len(record)))
		e.Write([]byte(record))
	}
	e.Finish(false)

	d, err := ppmd.NewSymbolDecoder(bytes.NewReader(e.Bytes()), p)
	if err != nil {
		panic(err)
	}
	for range 2 {
		n, err := d.ReadByte()
		if err != nil {
			panic(err)
		}
		record := make([]byte, n)
		for i := range record {
			if record[i], err = d.ReadByte(); err != nil {
				panic(err)
			}
		}
		fmt.Printf("%s\n", record)
	}
	fmt.Println(d.Finished())
	// Output:
	// first
	// second
	// true
}

func TestSymbols(t *testing.T) {
	data := bytes.Repeat([]byte("symbol by symbol, or all at once; "), 500)
	for _, v := range []ppmd.Variant{ppmd.VariantH, ppmd.VariantI} {
		p := ppmd.Params{Variant: v, Order: 6, Memory: 1 << 20}
		for _, marker := range []bool{false, true} {
			want, err := ppmd.Compress(nil, data, p, ppmd.WithEndMarker(marker))
			if err != nil {
				t.Fatal(err)
			}
			e, _ := ppmd.NewSymbolEncoder(p)
			var got []byte
			for _, c := range data {
				e.WriteByte(c)
				got = append(got, e.Bytes()...)
				e.Discard(len(e.Bytes()))
			}
			if err := e.Finish(marker); err != nil || e.WriteByte(0) == nil {
				t.Fatal("finish", err)
			}
			if got = append(got, e.Bytes()...); !bytes.Equal(got, want) {
				t.Fatal(v, marker, "differs from Compress")
			}
			d, err := ppmd.NewSymbolDecoder(bytes.NewReader(got), p)
			if err != nil {
				t.Fatal(err)
			}
			for i, c := range data {
				if b, err := d.ReadByte(); err != nil || b != c {
					t.Fatal(v, marker, i, err)
				}
			}
			if !marker && (!d.Finished() || d.InputOffset() != int64(len(got))) {
				t.Error(v, marker, d.Finished(), d.InputOffset(), len(got))
			}
			if marker {
				if _, err := d.ReadByte(); err != io.EOF || !d.Finished() || d.InputOffset() != int64(len(got)) {
					t.Error(v, "end marker", err, d.Finished())
				}
			}
		}
		if _, err := ppmd.NewSymbolDecoder(bytes.NewReader(nil), p); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Error(v, "empty input", err)
		}
		if _, err := ppmd.NewSymbolDecoder(bytes.NewReader(nil), p, ppmd.WithLimits(ppmd.Limits{MaxMemory: 1 << 16})); !errors.Is(err, ppmd.ErrLimit) {
			t.Error(v, "memory limit", err)
		}
	}
}

func FuzzSymbolDecoder(f *testing.F) {
	for _, v := range []ppmd.Variant{ppmd.VariantH, ppmd.VariantI} {
		packed, _ := ppmd.Compress(nil, []byte("seed seed seed"), ppmd.Params{Variant: v, Order: 4, Memory: 1 << 16}, ppmd.WithEndMarker(true))
		f.Add(packed, v == ppmd.VariantI)
	}
	f.Fuzz(func(t *testing.T, src []byte, i bool) {
		p := ppmd.Params{Variant: ppmd.VariantH, Order: 4, Memory: 1 << 16}
		if i {
			p.Variant = ppmd.VariantI
		}
		d, err := ppmd.NewSymbolDecoder(bytes.NewReader(src), p)
		if err != nil {
			return
		}
		for range 1 << 16 {
			if _, err := d.ReadByte(); err != nil {
				return
			}
		}
	})
}
