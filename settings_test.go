package onearchive_test

import (
	"errors"
	"io"
	"io/fs"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/bzip2/bzip2core"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/filter"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/lz4"
	"recursiveai.org/go/onearchive/lzip"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzx"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/xz"
	"recursiveai.org/go/onearchive/zip"
	"recursiveai.org/go/onearchive/zlib"
	"recursiveai.org/go/onearchive/zstd"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// A setting that cannot be used matches fs.ErrInvalid in every package.
func TestSettingsAreInvalid(t *testing.T) {
	addFile := func(f onearchive.Format, opts ...onearchive.CreateOption) error {
		w, err := onearchive.NewWriter(io.Discard, append(opts, onearchive.WithFormat(f))...)
		if err != nil {
			return err
		}
		return w.Add(&onearchive.Entry{Name: "a"}, []byte("a"))
	}
	for _, c := range []struct {
		name string
		try  func() error
	}{
		{"flate level", func() (e error) { _, e = flate.NewWriter(io.Discard, 99); return }},
		{"flate strategy", func() (e error) { _, e = flate.NewWriter(io.Discard, 6, flate.WithStrategy(99)); return }},
		{"flate Compress level", func() (e error) { _, e = flate.Compress(nil, nil, -1); return }},
		{"zlib level", func() (e error) { _, e = zlib.NewWriter(io.Discard, 99); return }},
		{"gzip level", func() (e error) { _, e = gzip.NewWriter(io.Discard, 99); return }},
		{"gzip header extra", func() (e error) {
			_, e = gzip.Compress(nil, nil, 6, gzip.WithHeader(gzip.Header{Extra: make([]byte, 1<<16)}))
			return
		}},
		{"gzip header zero byte", func() (e error) {
			_, e = gzip.Compress(nil, nil, 6, gzip.WithHeader(gzip.Header{Name: "a\x00"}))
			return
		}},
		{"gzip header charset", func() (e error) {
			_, e = gzip.Compress(nil, nil, 6, gzip.WithHeader(gzip.Header{Comment: "€"}))
			return
		}},
		{"deflate64 level", func() (e error) { _, e = deflate64.NewWriter(io.Discard, 10); return }},
		{"bzip2 level", func() (e error) { _, e = bzip2.NewWriter(io.Discard, 0); return }},
		{"bzip2 code length", func() (e error) { _, e = bzip2.NewWriter(io.Discard, 9, bzip2.WithMaxCodeLength(99)); return }},
		{"bzip2core run level", func() (e error) { var r *bzip2core.RunEncoder; r, e = bzip2core.NewRunEncoder(0); _ = r; return }},
		{"brotli quality", func() (e error) { _, e = brotli.NewWriter(io.Discard, 12); return }},
		{"brotli window", func() (e error) { _, e = brotli.NewWriter(io.Discard, 5, brotli.WithWindowBits(99)); return }},
		{"brotli mode", func() (e error) { _, e = brotli.NewWriter(io.Discard, 5, brotli.WithMode(99)); return }},
		{"zstd level", func() (e error) { _, e = zstd.NewWriter(io.Discard, 99); return }},
		{"zstd window log", func() (e error) { _, e = zstd.NewWriter(io.Discard, 3, zstd.WithWindowLog(99)); return }},
		{"zstd content size", func() (e error) { _, e = zstd.NewWriter(io.Discard, 3, zstd.WithContentSize(-1)); return }},
		{"zstd job size", func() (e error) { _, e = zstd.NewWriter(io.Discard, 3, zstd.WithJobSize(-2)); return }},
		{"zstd overlap", func() (e error) { _, e = zstd.NewWriter(io.Discard, 3, zstd.WithOverlapSize(-1)); return }},
		{"zstd workers", func() (e error) { _, e = zstd.NewWriter(io.Discard, 3, zstd.WithWorkers(-1)); return }},
		{"zstd long distance", func() (e error) {
			_, e = zstd.NewWriter(io.Discard, 3, zstd.WithLongDistance(zstd.LongDistance{HashLog: 99}))
			return
		}},
		{"zstd seekable frame size", func() (e error) { _, e = zstd.NewSeekableWriter(io.Discard, 3, zstd.WithFrameSize(0)); return }},
		{"zstd seekable level", func() (e error) { _, e = zstd.NewSeekableWriter(io.Discard, 99); return }},
		{"zstd seekable content size", func() (e error) {
			_, e = zstd.NewSeekableWriter(io.Discard, 3, zstd.WithFrameOptions(zstd.WithContentSize(1)))
			return
		}},
		{"zstd skippable variant", func() (e error) { _, e = zstd.AppendSkippableFrame(nil, 16, nil); return }},
		{"zstd training id", func() (e error) { _, e = zstd.Train(nil, zstd.WithTrainingID(1)); return }},
		{"zstd dictionary size", func() (e error) { _, e = zstd.Train(nil, zstd.WithDictionarySize(-1)); return }},
		{"zstdcore level", func() (e error) { _, e = zstdcore.LevelParameters(99, 0, 0); return }},
		{"zstdcore window log", func() (e error) { _, e = zstdcore.LevelParameters(3, 0, 99); return }},
		{"lz4 level", func() (e error) { _, e = lz4.NewWriter(io.Discard, 99); return }},
		{"lz4 block size", func() (e error) { _, e = lz4.NewWriter(io.Discard, 1, lz4.WithBlockSize(3)); return }},
		{"lz4 block level", func() (e error) { _, e = lz4.NewBlockEncoder(99); return }},
		{"lz4 fast encoder", func() (e error) { _, e = lz4.NewFastBlockEncoder(0, 12, 0); return }},
		{"lz4 dictionary size", func() (e error) { _, e = lz4.Train(nil, -1, 0); return }},
		{"lzma preset", func() (e error) { _, e = lzma.NewWriter(io.Discard, 10); return }},
		{"lzma properties", func() (e error) { _, e = lzma.NewWriter(io.Discard, 6, lzma.WithProperties(9, 0, 0)); return }},
		{"lzma raw reader", func() (e error) { _, e = lzma.NewRawReader(nil, lzma.Properties{LC: 9}, 0); return }},
		{"lzma2 literal bits", func() (e error) { _, _, e = lzma.CompressLZMA2(nil, nil, 6, lzma.WithProperties(4, 1, 0)); return }},
		{"xz preset", func() (e error) { _, e = xz.NewWriter(io.Discard, 10); return }},
		{"xz literal bits", func() (e error) {
			_, e = xz.NewWriter(io.Discard, 6, xz.WithLZMA(lzma.WithProperties(4, 1, 0)))
			return
		}},
		{"xz check", func() (e error) { _, e = xz.NewWriter(io.Discard, 6, xz.WithCheck(99)); return }},
		{"xz block size", func() (e error) { _, e = xz.NewWriter(io.Discard, 6, xz.WithBlockSize(-1)); return }},
		{"xz filter", func() (e error) { _, e = xz.NewWriter(io.Discard, 6, xz.WithFilters(xz.Filter{Distance: 999})); return }},
		{"xz filter count", func() (e error) { _, e = xz.NewWriter(io.Discard, 6, xz.WithFilters(make([]xz.Filter, 9)...)); return }},
		{"lzip level", func() (e error) { _, e = lzip.NewWriter(io.Discard, 10); return }},
		{"lzip match length", func() (e error) { _, e = lzip.NewWriter(io.Discard, 6, lzip.WithMatchLength(4)); return }},
		{"lzip member size", func() (e error) { _, e = lzip.NewWriter(io.Discard, 6, lzip.WithMemberSize(-1)); return }},
		{"lzip dictionary size", func() (e error) { _, e = lzip.NewWriter(io.Discard, 6, lzip.WithDictionarySize(1)); return }},
		{"ppmd variant", func() (e error) { _, e = ppmd.NewWriter(io.Discard, ppmd.Params{Variant: 9}); return }},
		{"ppmd order", func() (e error) {
			_, e = ppmd.NewWriter(io.Discard, ppmd.Params{Variant: ppmd.VariantH, Order: 99, Memory: 1 << 20})
			return
		}},
		{"ppmd memory", func() (e error) {
			_, e = ppmd.NewReader(nil, ppmd.Params{Variant: ppmd.VariantH, Order: 6, Memory: 1}, 0)
			return
		}},
		{"ppmd restore", func() (e error) {
			_, e = ppmd.Compress(nil, nil, ppmd.Params{Variant: ppmd.VariantH, Order: 6, Memory: 1 << 20, Restore: 9})
			return
		}},
		{"lzx window", func() (e error) { _, e = lzx.NewDecoder(99); return }},
		{"filter arch", func() (e error) { _, e = filter.NewEncoder(99, 0); return }},
		{"filter start", func() (e error) { _, e = filter.NewDecoder(filter.ARM, 1); return }},
		{"filter distance", func() (e error) { _, e = filter.NewDeltaEncoder(0); return }},
		{"zip level", func() (e error) { e = zip.NewWriter(io.Discard, zip.WithLevel(99)).Close(); return }},
		{"zip level of a method", func() (e error) {
			e = zip.NewWriter(io.Discard, zip.WithLevel(0)).Add(&zip.Header{Name: "a", Method: zip.BZip2}, []byte("a"))
			return
		}},
		{"zip encryption", func() (e error) {
			e = zip.NewWriter(io.Discard, zip.WithEncryption(zip.ZipCrypto, "p")).Close()
			return
		}},
		{"zip empty password", func() (e error) { e = zip.NewWriter(io.Discard, zip.WithEncryption(zip.AES256, "")).Close(); return }},
		{"zip zip64 mode", func() (e error) { e = zip.NewWriter(io.Discard, zip.WithZip64(99)).Close(); return }},
		{"sevenzip level", func() (e error) { e = sevenzip.NewWriter(io.Discard, sevenzip.WithLevel(10)).Close(); return }},
		{"sevenzip method", func() (e error) { e = sevenzip.NewWriter(io.Discard, sevenzip.WithMethod(99)).Close(); return }},
		{"sevenzip empty password", func() (e error) { e = sevenzip.NewWriter(io.Discard, sevenzip.WithEncryption("")).Close(); return }},
		{"sevenzip lzma preset", func() (e error) { e = sevenzip.NewWriter(io.Discard, sevenzip.WithLZMA(10)).Close(); return }},
		{"sevenzip lzma2 literal bits", func() error {
			w := sevenzip.NewWriter(io.Discard, sevenzip.WithLZMA(5, lzma.WithProperties(4, 1, 0)))
			return errors.Join(w.Add(&sevenzip.Header{Name: "a"}, []byte("a")), w.Close())
		}},
		{"tar format", func() (e error) { e = tar.NewWriter(io.Discard, tar.WithFormat(tar.FormatGNU)).Close(); return }},
		{"tar record size", func() (e error) { e = tar.NewWriter(io.Discard, tar.WithRecordSize(7)).Close(); return }},
		{"cpio block size", func() (e error) { e = cpio.NewWriter(io.Discard, cpio.WithBlockSize(-1)).Close(); return }},
		{"ar format", func() (e error) { e = ar.NewWriter(io.Discard, ar.WithFormat(99)).Close(); return }},
		{"iso level", func() (e error) { e = iso9660.NewWriter(io.Discard, iso9660.WithLevel(9)).Close(); return }},
		{"cfb version", func() (e error) { e = cfb.NewWriter(io.Discard, cfb.WithVersion(9)).Close(); return }},
		{"root gzip level", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatTar), onearchive.WithCompression(onearchive.Gzip), onearchive.WithLevel(99))
			return
		}},
		{"root bzip2 single level", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatSingle), onearchive.WithCompression(onearchive.BZip2), onearchive.WithLevel(99))
			return
		}},
		{"root zip level", func() (e error) { e = addFile(onearchive.FormatZip, onearchive.WithLevel(99)); return }},
		{"root 7z level", func() (e error) { e = addFile(onearchive.FormatSevenZip, onearchive.WithLevel(99)); return }},
		{"root zip method", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatZip), onearchive.WithZipMethod(77))
			return
		}},
		{"root format", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatCab))
			return
		}},
		{"root compression", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatTar), onearchive.WithCompression(99))
			return
		}},
		{"root comment", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatTar), onearchive.WithComment("c"))
			return
		}},
		{"root password", func() (e error) {
			_, e = onearchive.NewWriter(io.Discard, onearchive.WithFormat(onearchive.FormatTar), onearchive.WithPassword("p"))
			return
		}},
		{"root opening compression", func() (e error) { _, e = onearchive.OpenBytes([]byte("x"), onearchive.WithCompression(99)); return }},
		{"root opening format", func() (e error) { _, e = onearchive.OpenBytes([]byte("x"), onearchive.WithFormat(99)); return }},
	} {
		if err := c.try(); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: %v does not match fs.ErrInvalid", c.name, err)
		}
	}
}
