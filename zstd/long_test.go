package zstd

import (
	"bytes"
	"testing"
)

// far returns n bytes of noise that repeat after gap other bytes.
func far(n, gap int) []byte {
	all := noise(n + gap)
	return append(all, all[:n]...)
}

func mixed(n int) []byte {
	b := far(n/4, n/4)
	for i := 0; len(b) < n; i++ {
		b = append(b, "record "...)
		b = append(b, byte('a'+i%17), byte('a'+i/29%26), ' ', byte('0'+i%10), '\n')
	}
	return b[:n]
}

func roundTrip(t testing.TB, src, out []byte, opts ...ReaderOption) {
	t.Helper()
	opts = append(opts, WithLimits(Limits{MaxWindowSize: 1 << 28}))
	got, err := Decompress(nil, out, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src) {
		t.Fatalf("round trip: %d bytes back of %d", len(got), len(src))
	}
}

func compress(t testing.TB, src []byte, level int, opts ...WriterOption) []byte {
	t.Helper()
	out, err := Compress(nil, src, level, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLongDistance(t *testing.T) {
	src := far(1<<20, 6<<20)
	for _, level := range []int{-5, 1, 3, 9, 16} {
		out := compress(t, src, level, WithLongDistance(LongDistance{}))
		roundTrip(t, src, out)
		if len(out) > len(src)-900<<10 {
			t.Errorf("level %d: %d bytes of %d, the far repeat was not found", level, len(out), len(src))
		}
		// A declared size gives the streamed frame the same bytes.
		if got := write(t, src, level, 100_000, WithLongDistance(LongDistance{}), WithContentSize(int64(len(src)))); !bytes.Equal(got, out) {
			t.Errorf("level %d: streamed bytes differ", level)
		}
		roundTrip(t, src, write(t, src, level, 70_000, WithLongDistance(LongDistance{})))
	}
}

func TestLongDistanceSlides(t *testing.T) {
	src := mixed(3 << 20)
	p := WithLongDistance(LongDistance{HashLog: 12, MinMatch: 16, RateLog: 1})
	for _, level := range []int{1, 3, 6, 13, 19} {
		opts := []WriterOption{p, WithWindowLog(17), WithChecksum()}
		out := compress(t, src, level, opts...)
		roundTrip(t, src, out)
		if got := write(t, src, level, 33_333, append(opts, WithContentSize(int64(len(src))))...); !bytes.Equal(got, out) {
			t.Errorf("level %d: streamed bytes differ", level)
		}
	}
}

func TestLongDistanceOptions(t *testing.T) {
	for _, p := range []LongDistance{{HashLog: 5}, {HashLog: 27}, {BucketLog: 5}, {MinMatch: 15}, {MinMatch: 4097}, {RateLog: 25}, {RateLog: -1}} {
		if _, err := Compress(nil, nil, 1, WithLongDistance(p)); err == nil {
			t.Errorf("%+v was accepted", p)
		}
	}
}
