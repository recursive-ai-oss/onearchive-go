package zstd

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"

	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

func seekable(t testing.TB, src []byte, opts ...SeekableOption) []byte {
	t.Helper()
	out, err := CompressSeekable(nil, src, 3, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSeekable(t *testing.T) {
	src := mixed(300_000)
	dict := testDictionary(t)
	for name, opts := range map[string][]SeekableOption{
		"one frame":    nil,
		"frames":       {WithFrameSize(65536)},
		"no checksums": {WithFrameSize(1000), WithoutSeekTableChecksums()},
		"dictionary":   {WithFrameSize(4096), WithFrameOptions(WithWriterDictionary(dict), WithChecksum())},
	} {
		file := seekable(t, src, opts...)
		roundTrip(t, src, file, WithDictionary(dict))
		got, err := DecompressSeekable(nil, file, WithDictionary(dict))
		if err != nil || !bytes.Equal(got, src) {
			t.Fatalf("%s: %v", name, err)
		}

		var chunked bytes.Buffer
		z, err := NewSeekableWriter(&chunked, 3, opts...)
		if err != nil {
			t.Fatal(err)
		}
		for at := 0; at < len(src); at += 777 {
			if _, err := z.Write(src[at:min(at+777, len(src))]); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(chunked.Bytes(), file) {
			t.Errorf("%s: chunked writes give other bytes", name)
		}
		if z.BytesIn() != int64(len(src)) || z.BytesOut() != int64(len(file)) {
			t.Errorf("%s: counters %d, %d", name, z.BytesIn(), z.BytesOut())
		}

		s, err := NewSeekableReader(bytes.NewReader(file), int64(len(file)), WithDictionary(dict))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Verify(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		table := s.Table()
		parsed, err := zstdcore.ParseSeekTable(file[table.CompressedSize():], int64(len(file)), Limits{})
		if err != nil || !bytes.Equal(parsed.AppendTo(nil), file[table.CompressedSize():]) || parsed.EncodedLen() != len(file)-int(table.CompressedSize()) {
			t.Errorf("%s: the table does not encode back", name)
		}
		var wg sync.WaitGroup
		for k := range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := make([]byte, 5000)
				for off := k * 1000; off < len(src)+5000; off += 37_000 {
					n, err := s.ReadAt(p, int64(off))
					want := src[min(off, len(src)):min(off+len(p), len(src))]
					if !bytes.Equal(p[:n], want) || (n < len(p)) != (err == io.EOF) {
						t.Errorf("%s: ReadAt(%d) = %d, %v", name, off, n, err)
						return
					}
				}
			}()
		}
		wg.Wait()
		if _, err := s.Seek(-100, io.SeekEnd); err != nil {
			t.Fatal(err)
		}
		if tail, err := io.ReadAll(s); err != nil || !bytes.Equal(tail, src[len(src)-100:]) {
			t.Errorf("%s: tail: %v", name, err)
		}
		part, err := DecompressRange([]byte("x"), file, 123_456, 70_000, WithDictionary(dict))
		if err != nil || !bytes.Equal(part[1:], src[123_456:193_456]) {
			t.Errorf("%s: range: %v", name, err)
		}
	}
}

func TestSeekableEmptyAndOptions(t *testing.T) {
	file := seekable(t, nil)
	if len(file) != 17 {
		t.Fatalf("empty file of %d bytes", len(file))
	}
	if got, err := DecompressSeekable(nil, file); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	for _, o := range []SeekableOption{WithFrameSize(0), WithFrameSize(MaxFrameSize + 1), WithFrameOptions(WithContentSize(1))} {
		if _, err := NewSeekableWriter(io.Discard, 3, o); err == nil {
			t.Error("a bad option was accepted")
		}
	}
	var w closeWriter
	z, err := NewSeekableWriter(&w, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil || w.closed {
		t.Error("Close closed the underlying writer, or failed", err)
	}
	if _, err := z.Write([]byte("more")); err == nil {
		t.Error("write after Close")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CompressSeekableContext(ctx, nil, []byte("content"), 3); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestSeekableDamaged(t *testing.T) {
	src := mixed(10_000)
	file := seekable(t, src, WithFrameSize(1000))
	table, err := ReadSeekTable(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	at := int(table.CompressedSize())
	damaged := func(off int, v uint32) []byte {
		b := bytes.Clone(file)
		binary.LittleEndian.PutUint32(b[off:], v)
		return b
	}
	for name, c := range map[string]struct {
		file []byte
		want error
	}{
		"short":             {file[:16], ErrFormat},
		"magic":             {damaged(len(file)-4, 0), ErrFormat},
		"count":             {damaged(len(file)-9, 9), ErrFormat},
		"huge count":        {damaged(len(file)-9, 1<<31), ErrLimit},
		"table magic":       {damaged(at, 0), ErrFormat},
		"table size":        {damaged(at+4, 5), ErrFormat},
		"compressed size":   {damaged(at+8, 7), ErrFormat},
		"sizes add up":      {damaged(at+8, 900), ErrFormat},
		"content too long":  {damaged(at+12, 1<<30), ErrLimit},
		"content too small": {damaged(at+12, 999), ErrFormat},
		"content too large": {damaged(at+12, 1001), ErrFormat},
		"checksum":          {damaged(at+16, 0), ErrChecksum},
		"frame":             {damaged(0, 0), ErrFormat},
	} {
		if _, err := DecompressSeekable(nil, c.file); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for limits, want := range map[Limits]bool{
		{MaxEntries: 10}: true, {MaxEntries: 9}: false, {MaxEntrySize: 1000}: true, {MaxEntrySize: 999}: false,
		{MaxTotalSize: 10_000}: true, {MaxTotalSize: 9999}: false,
	} {
		_, err := DecompressSeekable(nil, file, WithLimits(limits))
		if (err == nil) != want || (!want && !errors.Is(err, ErrLimit)) {
			t.Errorf("%+v: %v", limits, err)
		}
	}
}

func FuzzSeekTable(f *testing.F) {
	for _, file := range [][]byte{
		seekable(f, nil),
		seekable(f, mixed(3000), WithFrameSize(1000)),
		seekable(f, mixed(3000), WithFrameSize(1000), WithoutSeekTableChecksums()),
	} {
		f.Add(file)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		zstdcore.ReadSeekFooter(bytes.NewReader(b), int64(len(b)), Limits{})
		zstdcore.ParseSeekTable(b, int64(len(b))+8, Limits{})
		DecompressSeekable(nil, b, WithLimits(Limits{MaxTotalSize: 1 << 20, MaxEntrySize: 1 << 20}))
		table, err := ReadSeekTable(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		parsed, err := zstdcore.ReadSeekTable(bytes.NewReader(b), int64(len(b)), Limits{})
		if err != nil || parsed.CompressedSize()+int64(parsed.EncodedLen()) != int64(len(b)) {
			t.Fatal("the table does not account for the file")
		}
		if i := table.Find(table.Size() - 1); table.Size() > 0 && i < 0 {
			t.Fatal("the last byte has no frame")
		}
	})
}
