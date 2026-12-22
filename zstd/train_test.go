package zstd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
)

// records returns n small JSON records, from the from-th on.
func records(from, n int) [][]byte {
	s := make([][]byte, n)
	for i := range s {
		v := from + i
		s[i] = fmt.Appendf(nil, `{"id":%d,"name":"player-%d","score":%d,"online":%t,"region":"%s"}`+"\n",
			v*7919%100000, v*31%997, v*v%10007, v%3 == 0, []string{"north", "south", "east"}[v%3])
	}
	return s
}

func total(t testing.TB, samples [][]byte, opts ...WriterOption) (n int) {
	t.Helper()
	for _, s := range samples {
		out := compress(t, s, 3, opts...)
		var dicts []ReaderOption
		cfg, _ := newWriterConfig(3, opts)
		if cfg.dict != nil {
			dicts = append(dicts, WithDictionary(cfg.dict))
		}
		roundTrip(t, s, out, dicts...)
		n += len(out)
	}
	return n
}

func TestTrain(t *testing.T) {
	samples, fresh := records(0, 600), records(5000, 200)
	plain := total(t, fresh)
	for name, opts := range map[string][]TrainOption{
		"defaults":   nil,
		"cover":      {WithAlgorithm(Cover)},
		"exhaustive": {WithExhaustiveSearch(), WithSegmentSizes(16, 64, 256), WithScores(ScoreFrequency, ScoreSquareRoot)},
		"fixed":      {WithParameters(CoverParameters{})},
		"dmer 16":    {WithParameters(CoverParameters{SegmentSize: 64, DmerSize: 16}), WithAlgorithm(Cover)},
		"all":        {WithTrainingPercent(100), WithAcceleration(3), WithHashBits(8)},
		"limited":    {WithTrainingPercent(1), WithMaxTrainingBytes(5000), WithMaxScoringSamples(3), WithScoringLevel(19)},
	} {
		for _, size := range []int{256, 1024, 8192} {
			o := append([]TrainOption{WithDictionarySize(size)}, opts...)
			d, err := Train(samples, o...)
			if err != nil {
				t.Fatalf("%s %d: %v", name, size, err)
			}
			if len(d.Bytes()) > size || d.ID() <= lastReservedBelow || !d.HasEntropyTables() {
				t.Errorf("%s %d: %d bytes, id %d", name, size, len(d.Bytes()), d.ID())
			}
			with := total(t, fresh, WithWriterDictionary(d))
			t.Logf("%s %d: %d bytes without, %d with", name, size, plain, with)
			if size > 256 && with >= plain*8/10 {
				t.Errorf("%s %d: %d bytes without the dictionary, %d with it", name, size, plain, with)
			}
			again, err := Train(samples, append(o, WithTrainingWorkers(1))...)
			if err != nil || !bytes.Equal(again.Bytes(), d.Bytes()) {
				t.Errorf("%s %d: not the same again with one worker", name, size)
			}
		}
	}
}

func TestTrainEdges(t *testing.T) {
	for name, samples := range map[string][][]byte{
		"eight bytes": {[]byte("abcdefgh")},
		"one sample":  {noise(5000)},
		"noise":       {noise(3000), noise(3001), noise(3002), noise(3003)},
		"zeros":       {make([]byte, 100_000), make([]byte, 100_000)},
		"long":        {mixed(300_000), mixed(300_000)},
		"with empty":  {nil, []byte("abcdabcd"), nil, []byte("abcdabcd")},
	} {
		for _, size := range []int{256, DefaultDictionarySize} {
			d, err := Train(samples, WithDictionarySize(size))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(d.Bytes()) > size {
				t.Errorf("%s: %d bytes, over %d", name, len(d.Bytes()), size)
			}
			for _, s := range samples {
				roundTrip(t, s, compress(t, s, 19, WithWriterDictionary(d)), WithDictionary(d))
			}
		}
	}
	for _, samples := range [][][]byte{nil, {nil, nil}, {[]byte("1234567")}} {
		if _, err := Train(samples); !errors.Is(err, ErrDictionary) {
			t.Errorf("%q: %v", samples, err)
		}
	}
	for i, o := range []TrainOption{
		WithDictionarySize(255), WithTrainingID(1), WithTrainingID(32767), WithTrainingID(1 << 31), WithAlgorithm(2),
		WithParameters(CoverParameters{DmerSize: 1}), WithParameters(CoverParameters{DmerSize: 17}),
		WithParameters(CoverParameters{SegmentSize: 4}), WithSegmentSizes(), WithDmerSizes(), WithDmerSizes(17), WithScores(),
		WithSegmentSizes(4), WithAcceleration(0), WithHashBits(25), WithTrainingPercent(0), WithScoringLevel(23),
		WithMaxScoringSamples(0), WithMaxTrainingBytes(0), WithTrainingWorkers(-1),
	} {
		if _, err := Train(records(0, 10), o); err == nil {
			t.Errorf("bad option %d was accepted", i)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TrainContext(ctx, records(0, 100)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	for _, n := range []int{1, 3, 20} {
		if _, err := TrainContext(newCancelAfter(n), records(0, 500), WithDictionarySize(4096)); !errors.Is(err, context.Canceled) {
			t.Errorf("after %d: %v", n, err)
		}
	}
}

func TestBuildDictionary(t *testing.T) {
	samples := records(0, 100)
	content := bytes.Join(samples[:20], nil)
	d, err := BuildDictionary(content, samples, 70000)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID() != 70000 || !bytes.Equal(d.Content(), content) {
		t.Fatal("id or content changed")
	}
	again, err := BuildDictionary(d.Bytes(), samples, 0)
	if err != nil || !bytes.Equal(again.Bytes(), d.Bytes()) {
		t.Fatal("rebuilding a dictionary changed it", err)
	}
	if _, err := BuildDictionary(content, nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildDictionary(content[:7], samples, 0); !errors.Is(err, ErrDictionary) {
		t.Error(err)
	}
	if _, err := BuildDictionary(content, samples, 5); err == nil {
		t.Error("a reserved id was accepted")
	}
}
