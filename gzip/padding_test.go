package gzip

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// gzip 1.15 and Python's gzip module both accept zero bytes after the last
// member. Zeros followed by another member split them (gzip drops the member
// with a warning, Python reads it), so that is refused.
func TestZeroPadding(t *testing.T) {
	member := func(s string) []byte {
		var b bytes.Buffer
		w, err := NewWriter(&b, DefaultLevel)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(s))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	a, b := member("hello "), member("world")
	zeros := func(n int) []byte { return make([]byte, n) }
	join := func(p ...[]byte) []byte { return bytes.Join(p, nil) }
	for _, c := range []struct {
		name string
		in   []byte
		want string
		ok   bool
	}{
		{"one zero", join(a, zeros(1)), "hello ", true},
		{"two zeros", join(a, zeros(2)), "hello ", true},
		{"longer than the buffers", join(a, zeros(1<<20+3)), "hello ", true},
		{"after two members", join(a, b, zeros(9)), "hello world", true},
		{"then junk", join(a, zeros(5), []byte{'x'}), "", false},
		{"junk far in", join(a, zeros(1<<20), []byte{1}), "", false},
		{"then a member", join(a, zeros(1), b), "", false},
		{"then a member after a block", join(a, zeros(512), b), "", false},
		{"then half a magic number", join(a, zeros(1), []byte{0x1f}), "", false},
		{"nothing but zeros", zeros(20), "", false},
	} {
		check := func(how string, got []byte, err error) {
			t.Helper()
			if c.ok && (err != nil || string(got) != c.want) || !c.ok && !errors.Is(err, ErrFormat) {
				t.Errorf("%s, %s: %q, %v", c.name, how, got, err)
			}
		}
		got, err := Decompress(nil, c.in)
		check("one call", got, err)
		z := NewReader(bytes.NewReader(c.in))
		got, err = io.ReadAll(z)
		check("stream", got, err)
		if c.ok && z.InputOffset() != int64(len(c.in)) {
			t.Errorf("%s: used %d of %d bytes", c.name, z.InputOffset(), len(c.in))
		}
		var w bytes.Buffer
		_, err = io.Copy(&w, NewReader(iotest.OneByteReader(bytes.NewReader(c.in))))
		check("one byte in", w.Bytes(), err)
		got, err = io.ReadAll(iotest.OneByteReader(NewReader(bytes.NewReader(c.in))))
		check("one byte out", got, err)

		// Member by member.
		z = NewReader(bytes.NewReader(c.in), WithSingleMember())
		got, err = nil, nil
		for err == nil {
			var p []byte
			p, err = io.ReadAll(z)
			got = append(got, p...)
			if err == nil {
				err = z.Next()
			}
		}
		if err == io.EOF {
			err = nil
			if z.Next() != io.EOF {
				t.Errorf("%s: Next after the end", c.name)
			}
		}
		check("member by member", got, err)
	}

	// With WithTrailingData the zeros are ignored, not used.
	in := join(a, zeros(100))
	z := NewReader(bytes.NewReader(in), WithTrailingData())
	if got, err := io.ReadAll(z); err != nil || string(got) != "hello " || z.InputOffset() != int64(len(a)) || len(z.Buffered()) != 100 {
		t.Errorf("trailing data allowed: %q, %v, used %d, %d buffered", got, err, z.InputOffset(), len(z.Buffered()))
	}

	// An error of the source inside the padding is not the end of the input.
	broken := errors.New("broken")
	_, err := io.ReadAll(NewReader(io.MultiReader(bytes.NewReader(join(a, zeros(10))), iotest.ErrReader(broken))))
	if !errors.Is(err, broken) {
		t.Error(err)
	}
}
