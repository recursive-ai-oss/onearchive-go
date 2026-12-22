package zstd

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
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

func TestJobs(t *testing.T) {
	src := mixed(600_000)
	dict := testDictionary(t)
	cases := map[string][]WriterOption{
		"plain":      nil,
		"no overlap": {WithOverlapSize(0)},
		"checksum":   {WithChecksum(), WithOverlapSize(1 << 20)},
		"long":       {WithLongDistance(LongDistance{}), WithOverlapSize(0)},
		"long slide": {WithLongDistance(LongDistance{MinMatch: 16}), WithWindowLog(18)},
		"dictionary": {WithWriterDictionary(dict)},
		"both":       {WithWriterDictionary(dict), WithLongDistance(LongDistance{MinMatch: 16}), WithWindowLog(17)},
	}
	for name, opts := range cases {
		for _, level := range []int{-1, 1, 3, 7, 13, 17} {
			if level > 3 && name != "long" && name != "both" {
				continue
			}
			with := func(more ...WriterOption) []WriterOption {
				return append(append([]WriterOption{WithJobSize(1)}, opts...), more...)
			}
			want := compress(t, src, level, with(WithWorkers(1))...)
			roundTrip(t, src, want, WithDictionary(dict))
			for _, workers := range []int{0, 3, 16} {
				if got := compress(t, src, level, with(WithWorkers(workers))...); !bytes.Equal(got, want) {
					t.Errorf("%s level %d: %d workers give other bytes", name, level, workers)
				}
				got := write(t, src, level, 50_000, with(WithWorkers(workers), WithContentSize(int64(len(src))))...)
				if !bytes.Equal(got, want) {
					t.Errorf("%s level %d: %d workers, streamed: other bytes", name, level, workers)
				}
			}
			a := write(t, src, level, 50_000, with(WithWorkers(1))...)
			b := write(t, src, level, 1<<20, with(WithWorkers(5))...)
			if !bytes.Equal(a, b) {
				t.Errorf("%s level %d: streams of unknown size differ", name, level)
			}
			roundTrip(t, src, a, WithDictionary(dict))
		}
	}
}

func TestJobsShortContent(t *testing.T) {
	for _, n := range []int{0, 1, 1000, 128 << 10, 128<<10 + 1, 300_000, 512 << 10, 512<<10 + 1} {
		src := mixed(max(n, 16))[:n]
		for _, level := range []int{1, 19} {
			job := WithJobSize(512 << 10)
			out := compress(t, src, level, job)
			roundTrip(t, src, out)
			if n <= 512<<10 {
				if !bytes.Equal(out, compress(t, src, level)) {
					t.Errorf("%d bytes, level %d: not as without jobs", n, level)
				}
				if !bytes.Equal(write(t, src, level, 9999, job), write(t, src, level, 9999)) {
					t.Errorf("%d bytes, level %d: stream not as without jobs", n, level)
				}
			}
		}
	}
}

func TestJobsFlush(t *testing.T) {
	src := mixed(1 << 20)
	var want []byte
	for _, workers := range []int{1, 4} {
		var out bytes.Buffer
		z, err := NewWriter(&out, 3, WithJobSize(AutoJobSize), WithWorkers(workers), WithChecksum())
		if err != nil {
			t.Fatal(err)
		}
		at := 0
		for _, to := range []int{0, 1, 100, 140_000, 140_001, 900_000, len(src), len(src)} {
			if _, err := z.Write(src[at:to]); err != nil {
				t.Fatal(err)
			}
			at = to
			if err := z.Flush(); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		roundTrip(t, src, out.Bytes())
		if want != nil && !bytes.Equal(out.Bytes(), want) {
			t.Error("workers change flushed output")
		}
		want = out.Bytes()
	}
}

// cancelAfter is a context that reports cancellation from its n-th Err call on.
type cancelAfter struct {
	context.Context
	n      chan struct{}
	cancel context.CancelFunc
}

func (c cancelAfter) Err() error {
	select {
	case <-c.n:
	default:
		c.cancel()
	}
	return c.Context.Err()
}

func newCancelAfter(n int) cancelAfter {
	ctx, cancel := context.WithCancel(context.Background())
	c := make(chan struct{}, n)
	for range n {
		c <- struct{}{}
	}
	return cancelAfter{ctx, c, cancel}
}

func TestCancelAndLeaks(t *testing.T) {
	before := runtime.NumGoroutine()
	src := mixed(2 << 20)
	jobs := []WriterOption{WithJobSize(1), WithWorkers(4)}
	for _, n := range []int{0, 1, 5, 12} {
		for _, opts := range [][]WriterOption{nil, jobs} {
			dst := []byte("kept")
			out, err := CompressContext(newCancelAfter(n), dst, src, 3, opts...)
			if !errors.Is(err, context.Canceled) || string(out) != "kept" {
				t.Fatalf("after %d: %v, %d bytes", n, err, len(out))
			}
			var buf bytes.Buffer
			z, err := NewWriter(&buf, 3, opts...)
			if err != nil {
				t.Fatal(err)
			}
			ctx := newCancelAfter(n)
			_, err = z.WriteContext(ctx, src)
			if err == nil {
				err = z.CloseContext(ctx)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("after %d: writer: %v", n, err)
			}
			if _, err := z.Write(src); !errors.Is(err, context.Canceled) {
				t.Fatalf("write after cancel: %v", err)
			}
		}
	}
	z, err := NewWriter(&bytes.Buffer{}, 3, jobs...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := z.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d goroutines, %d before", runtime.NumGoroutine(), before)
}

func TestJobOptions(t *testing.T) {
	for _, o := range []WriterOption{
		WithJobSize(-2), WithOverlapSize(-1), WithWorkers(-1),
		WithLongDistance(LongDistance{HashLog: 5}), WithLongDistance(LongDistance{HashLog: 27}),
		WithLongDistance(LongDistance{BucketLog: 5}), WithLongDistance(LongDistance{MinMatch: 15}),
		WithLongDistance(LongDistance{MinMatch: 4097}), WithLongDistance(LongDistance{RateLog: 25}),
		WithLongDistance(LongDistance{RateLog: -1}),
	} {
		if _, err := Compress(nil, nil, 1, o); err == nil {
			t.Error("an option out of range was accepted")
		}
	}
}
