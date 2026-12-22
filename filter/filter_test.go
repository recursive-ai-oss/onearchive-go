package filter

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"testing"
	"testing/iotest"
)

var all = []Arch{X86, PowerPC, IA64, ARM, ARMThumb, SPARC, ARM64, RISCV}

// convert runs c over b in pieces of at most step bytes of new data.
func convert(c Converter, b []byte, step int) []byte {
	b = bytes.Clone(b)
	for p, end := 0, 0; p < len(b); {
		end = min(len(b), end+step)
		p += c.Convert(b[p:end])
		if end == len(b) {
			break
		}
	}
	return b
}

// The hashes are of the output of "xz --format=raw" with each filter at start
// offset 4096, over the same data.
func TestBranchAgainstXZ(t *testing.T) {
	hashes := map[Arch]string{
		X86:      "1f93dcf61437238efa8aafd5f5ffd12bea3306c7ce691c3965e830a53d3a005b",
		PowerPC:  "a49d3d747e3d0128e41f3e30ed43d69f45c57f79589ef7eab8380a036c28cc53",
		IA64:     "b2026178428750c307212a930bbeaf7a2b3bc1409c06a498932663b9535de329",
		ARM:      "eb139264a5a224075199cc6e4d5555ba9ba3d9d7317c576de3c15e0663045f99",
		ARMThumb: "160e775cff5c0bfd47f2ea9013efba9c96371f4a30bc3a0408d68d54a7fca372",
		SPARC:    "42776500696cd0eede090e5e883aad91dfca396e197b01476aae1419cc68f236",
		ARM64:    "432dd03f60d4e1ca316123214063c9a4ad34b7147c2f9b9fcb36dea07d624f79",
		RISCV:    "65027dc47b88df5a6b2c89445ebfd0790dad12b7095371f89f9887f2a0c5b5b0",
	}
	for _, a := range all {
		in := gen(rand.New(rand.NewSource(int64(a))), a, 1<<16)
		enc, err := NewEncoder(a, 4096)
		if err != nil {
			t.Fatal(err)
		}
		dec, _ := NewDecoder(a, 4096)
		out := convert(enc, in, len(in))
		if sum := sha256.Sum256(out); hex.EncodeToString(sum[:]) != hashes[a] {
			t.Errorf("%v: encoded data differs", a)
		}
		for _, step := range []int{1, 7, 16, 1000} {
			enc.Reset()
			dec.Reset()
			if !bytes.Equal(convert(enc, in, step), out) {
				t.Errorf("%v: step %d encodes differently", a, step)
			}
			if !bytes.Equal(convert(dec, out, step), in) {
				t.Errorf("%v: step %d does not decode back", a, step)
			}
		}
	}
}

// A converted x86 operand must not make the opcode before it look convertible.
func TestX86Overlap(t *testing.T) {
	enc, _ := NewEncoder(X86, 0)
	dec, _ := NewDecoder(X86, 0)
	r := rand.New(rand.NewSource(1))
	in := make([]byte, 64)
	for range 100000 {
		for i := range in {
			in[i] = []byte{0xE8, 0xE9, 0, 0xFF, 1}[r.Intn(5)]
		}
		enc.Reset()
		dec.Reset()
		if !bytes.Equal(convert(dec, convert(enc, in, 64), 64), in) {
			t.Fatalf("no round trip: % x", in)
		}
	}
}

func TestDelta(t *testing.T) {
	in := gen(rand.New(rand.NewSource(1)), X86, 5000)
	for _, d := range []int{1, 2, 4, 255, 256} {
		enc, err := NewDeltaEncoder(d)
		if err != nil {
			t.Fatal(err)
		}
		dec, _ := NewDeltaDecoder(d)
		out := convert(enc, in, 333)
		for i, c := range in {
			var back byte
			if i >= d {
				back = in[i-d]
			}
			if out[i] != c-back {
				t.Fatalf("distance %d: byte %d is %d", d, i, out[i])
			}
		}
		if !bytes.Equal(convert(dec, out, 77), in) {
			t.Fatalf("distance %d does not decode back", d)
		}
	}
}

func TestArguments(t *testing.T) {
	for _, a := range all {
		if _, err := NewDecoder(a, uint32(a.Alignment())); err != nil {
			t.Error(err)
		}
		if a.Alignment() > 1 {
			if _, err := NewEncoder(a, 1); err == nil {
				t.Errorf("%v took a misaligned start", a)
			}
		}
	}
	if _, err := NewEncoder(0, 0); err == nil || Arch(3).Alignment() != 0 || Arch(200).String() != "Arch(200)" {
		t.Error("an unknown architecture was accepted")
	}
	for _, d := range []int{-1, 0, 257} {
		if _, err := NewDeltaDecoder(d); err == nil {
			t.Errorf("distance %d was accepted", d)
		}
	}
}

type closeRecorder struct {
	bytes.Buffer
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestStreams(t *testing.T) {
	in := gen(rand.New(rand.NewSource(2)), ARM64, 3*bufferSize+3)
	enc, _ := NewEncoder(ARM64, 0)
	want := convert(enc, in, len(in))
	sink := &closeRecorder{}
	w := NewWriter(sink, enc)
	for _, step := range []int{1, 100, len(in)} {
		sink.Reset()
		w.Reset(sink)
		kept := bytes.Clone(in)
		for i := 0; i < len(in); i += step {
			if _, err := w.Write(kept[i:min(i+step, len(in))]); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(sink.Bytes(), want) || !bytes.Equal(kept, in) || sink.closed {
			t.Fatalf("step %d: wrong output, changed input or closed sink", step)
		}
		if _, err := w.Write(in); !errors.Is(err, fs.ErrClosed) {
			t.Fatal("write after Close:", err)
		}
	}

	dec, _ := NewDecoder(ARM64, 0)
	src := &closeRecorder{}
	r := NewReader(src, dec)
	for _, wrap := range []func(io.Reader) io.Reader{
		func(r io.Reader) io.Reader { return r }, iotest.OneByteReader, iotest.DataErrReader,
	} {
		r.Reset(wrap(bytes.NewReader(want)))
		if err := iotest.TestReader(r, in); err != nil {
			t.Fatal(err)
		}
	}
	r.Reset(src)
	if err := r.Close(); err != nil || src.closed {
		t.Fatal("Close closed the source or failed", err)
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Fatal("read after Close:", err)
	}
	r.Reset(iotest.ErrReader(io.ErrClosedPipe))
	if _, err := r.Read(make([]byte, 1)); err != io.ErrClosedPipe {
		t.Fatal(err)
	}
}

// FuzzRoundTrip checks that every converter undoes itself on any data, however
// it is split.
func FuzzRoundTrip(f *testing.F) {
	for _, a := range all {
		f.Add(uint8(a), uint32(0), uint16(5), gen(rand.New(rand.NewSource(3)), a, 96))
	}
	f.Add(uint8(3), uint32(7), uint16(1), []byte("delta delta delta"))
	f.Fuzz(func(t *testing.T, kind uint8, start uint32, step uint16, data []byte) {
		var enc, dec Converter
		if a := Arch(kind % 12); a.Alignment() > 0 {
			start -= start % uint32(a.Alignment())
			enc, _ = NewEncoder(a, start)
			dec, _ = NewDecoder(a, start)
		} else {
			enc, _ = NewDeltaEncoder(1 + int(start%256))
			dec, _ = NewDeltaDecoder(1 + int(start%256))
		}
		out := convert(enc, data, 1+int(step))
		enc.Reset()
		if !bytes.Equal(convert(enc, data, len(data)+1), out) {
			t.Fatal("output depends on the split")
		}
		if !bytes.Equal(convert(dec, out, 1+int(step)/2), data) {
			t.Fatal("no round trip")
		}
	})
}
