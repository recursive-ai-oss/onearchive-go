package bench

import (
	"bytes"
	stdbzip2 "compress/bzip2"
	stdflate "compress/flate"
	stdgzip "compress/gzip"
	stdzlib "compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"

	abrotli "github.com/andybalholm/brotli"
	dbzip2 "github.com/dsnet/compress/bzip2"
	klzx "github.com/kentalee/go-lzx"
	kflate "github.com/klauspost/compress/flate"
	kgzip "github.com/klauspost/compress/gzip"
	kzlib "github.com/klauspost/compress/zlib"
	kzstd "github.com/klauspost/compress/zstd"
	brrr "github.com/molecule-man/go-brrr"
	plz4 "github.com/pierrec/lz4/v4"
	sdeflate64 "github.com/saranrapjs/deflate64"
	slzip "github.com/sorairolake/lzip-go"
	sppmd "github.com/stangelandcl/ppmd"
	rxz "github.com/therootcompany/xz"
	uxz "github.com/ulikunitz/xz"
	ulzma "github.com/ulikunitz/xz/lzma"

	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/bzip2"
	"recursiveai.org/go/onearchive/deflate64"
	"recursiveai.org/go/onearchive/flate"
	"recursiveai.org/go/onearchive/gzip"
	"recursiveai.org/go/onearchive/lz4"
	"recursiveai.org/go/onearchive/lzip"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzx"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/xz"
	"recursiveai.org/go/onearchive/zlib"
	"recursiveai.org/go/onearchive/zstd"
)

func compressRow(group, impl, level string, enc func() encoder, chk func() decoder) row {
	return row{group: group, op: "compress", impl: impl, level: level, enc: enc, dec: chk}
}

func decompressRow(group, impl, source string, src func() encoder, dec func() decoder) row {
	return row{group: group, op: "decompress", impl: impl, level: source, src: src, dec: dec}
}

// writing makes an encoder of a streaming writer, which it resets for a second
// use when the library can.
func writing[W io.WriteCloser](open func(io.Writer) (W, error)) func() encoder {
	return func() encoder {
		var w W
		made := false
		return func(dst io.Writer, in *input) error {
			reused := false
			if made {
				switch x := any(w).(type) {
				case interface{ Reset(io.Writer) }:
					x.Reset(dst)
					reused = true
				case interface{ Reset(io.Writer) error }:
					if err := x.Reset(dst); err != nil {
						return err
					}
					reused = true
				}
			}
			if !reused {
				var err error
				if w, err = open(dst); err != nil {
					return err
				}
				made = true
			}
			if _, err := w.Write(in.data); err != nil {
				return err
			}
			return w.Close()
		}
	}
}

// reading makes a decoder of a streaming reader, copied through a 64 KiB
// buffer and reset for a second use when the library can.
func reading[R io.Reader](open func(io.Reader) (R, error)) func() decoder {
	return func() decoder {
		var r R
		made := false
		src := new(bytes.Reader)
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, data []byte, _ int) error {
			src.Reset(data)
			reused := false
			if made {
				var err error
				reused = true
				switch x := any(r).(type) {
				case interface{ Reset(io.Reader) }:
					x.Reset(src)
				case interface{ Reset(io.Reader) error }:
					err = x.Reset(src)
				case interface{ Reset(io.Reader, []byte) error }:
					err = x.Reset(src, nil)
				default:
					reused = false
				}
				if err != nil {
					return err
				}
			}
			if !reused {
				var err error
				if r, err = open(src); err != nil {
					return err
				}
				made = true
			}
			_, err := io.CopyBuffer(dst, r, buf)
			return err
		}
	}
}

// fixed is the setting of a competitor: its row's level is "slot=setting".
type setting struct {
	name string
	enc  func() encoder
}

// rows builds the usual set of a codec: every level of ours, each competitor's
// settings, and one decompress row per source and decoder.
type codec struct {
	group  string
	levels []string
	ours   func(level string) func() encoder
	dec    func() decoder // ours
	peers  []peer
	// sources are the streams the decoders are timed on.
	sources []setting
}

type peer struct {
	impl     string
	asm      bool
	settings []setting
	dec      func() decoder
}

func (c codec) rows() []row {
	var rows []row
	// Ours is checked by the first competitor that decodes, theirs by ours.
	chk := c.dec
	for _, p := range c.peers {
		if p.dec != nil {
			chk = p.dec
			break
		}
	}
	for _, l := range c.levels {
		rows = append(rows, compressRow(c.group, "ours", l, c.ours(l), chk))
	}
	for _, p := range c.peers {
		for _, s := range p.settings {
			r := compressRow(c.group, p.impl, s.name, s.enc, c.dec)
			r.asm = p.asm
			rows = append(rows, r)
		}
	}
	for _, s := range c.sources {
		rows = append(rows, decompressRow(c.group, "ours", s.name, s.enc, c.dec))
		for _, p := range c.peers {
			if p.dec != nil {
				r := decompressRow(c.group, p.impl, s.name, s.enc, p.dec)
				r.asm = p.asm
				rows = append(rows, r)
			}
		}
	}
	return rows
}

func numbers(from, to int) []string {
	var s []string
	for i := from; i <= to; i++ {
		s = append(s, strconv.Itoa(i))
	}
	return s
}

// number reads a level name; "fastN" is the negative level -N.
func number(level string) int {
	sign := 1
	if len(level) > 4 && level[:4] == "fast" {
		level, sign = level[4:], -1
	}
	n, err := strconv.Atoi(level)
	if err != nil {
		panic(err)
	}
	return sign * n
}

func deflateRows() []row {
	type open = func(int) func() encoder
	family := func(group string, ours open, oursDec func() decoder, k open, kDec func() decoder, std open, stdDec func() decoder) []row {
		settings := func(o open, def int) []setting {
			return []setting{{"fastest=1", o(1)}, {"default=" + strconv.Itoa(def), o(def)}, {"max=9", o(9)}}
		}
		return codec{
			group: group, levels: numbers(1, 9), dec: oursDec,
			ours: func(l string) func() encoder { return ours(number(l)) },
			peers: []peer{
				// Its default build has no assembly here but does use unsafe loads.
				{impl: "klauspost", asm: true, settings: settings(k, 5), dec: kDec},
				{impl: "std", settings: settings(std, 6), dec: stdDec},
			},
			sources: []setting{{"std-6", std(6)}},
		}.rows()
	}
	rows := family("flate",
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*flate.Writer, error) { return flate.NewWriter(w, l) })
		},
		reading(func(r io.Reader) (*flate.Reader, error) { return flate.NewReader(r), nil }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*kflate.Writer, error) { return kflate.NewWriter(w, l) })
		},
		reading(func(r io.Reader) (io.ReadCloser, error) { return kflate.NewReader(r), nil }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*stdflate.Writer, error) { return stdflate.NewWriter(w, l) })
		},
		reading(func(r io.Reader) (io.ReadCloser, error) { return stdflate.NewReader(r), nil }))
	rows = append(rows, family("gzip",
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*gzip.Writer, error) { return gzip.NewWriter(w, l) })
		},
		reading(func(r io.Reader) (*gzip.Reader, error) { return gzip.NewReader(r), nil }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*kgzip.Writer, error) { return kgzip.NewWriterLevel(w, l) })
		},
		reading(func(r io.Reader) (*kgzip.Reader, error) { return kgzip.NewReader(r) }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*stdgzip.Writer, error) { return stdgzip.NewWriterLevel(w, l) })
		},
		reading(func(r io.Reader) (*stdgzip.Reader, error) { return stdgzip.NewReader(r) }))...)
	return append(rows, family("zlib",
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*zlib.Writer, error) { return zlib.NewWriter(w, l) })
		},
		reading(func(r io.Reader) (*zlib.Reader, error) { return zlib.NewReader(r), nil }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*kzlib.Writer, error) { return kzlib.NewWriterLevel(w, l) })
		},
		reading(func(r io.Reader) (io.ReadCloser, error) { return kzlib.NewReader(r) }),
		func(l int) func() encoder {
			return writing(func(w io.Writer) (*stdzlib.Writer, error) { return stdzlib.NewWriterLevel(w, l) })
		},
		reading(func(r io.Reader) (io.ReadCloser, error) { return stdzlib.NewReader(r) }))...)
}

// buffered makes an encoder of a one-shot function, which appends to a buffer
// that is kept and large enough beforehand.
func buffered(compress func(dst, src []byte) ([]byte, error)) func() encoder {
	return func() encoder {
		var buf []byte
		return func(dst io.Writer, in *input) error {
			if need := len(in.data) + len(in.data)/8 + 1<<16; cap(buf) < need {
				buf = make([]byte, 0, need)
			}
			out, err := compress(buf[:0], in.data)
			if err != nil {
				return err
			}
			_, err = dst.Write(out)
			return err
		}
	}
}

// whole makes a decoder of a one-shot function that is given no buffer, as a
// caller who does not know the size calls it.
func whole(decompress func(dst, src []byte) ([]byte, error)) func() decoder {
	return func() decoder {
		return func(dst io.Writer, src []byte, _ int) error {
			out, err := decompress(nil, src)
			if err != nil {
				return err
			}
			_, err = dst.Write(out)
			return err
		}
	}
}

func zstdRows() []row {
	levels := append([]string{"fast7", "fast5", "fast3", "fast1"}, numbers(1, zstd.MaxLevel)...)
	ours := func(l int, opts ...zstd.WriterOption) func() encoder {
		return writing(func(w io.Writer) (*zstd.Writer, error) { return zstd.NewWriter(w, l, opts...) })
	}
	theirs := func(l kzstd.EncoderLevel, workers int) func() encoder {
		return writing(func(w io.Writer) (*kzstd.Encoder, error) {
			return kzstd.NewWriter(w, kzstd.WithEncoderLevel(l), kzstd.WithEncoderConcurrency(workers))
		})
	}
	kDec := reading(func(r io.Reader) (*kzstd.Decoder, error) {
		return kzstd.NewReader(r, kzstd.WithDecoderConcurrency(1), kzstd.WithDecoderMaxWindow(zstd.DefaultMaxWindowSize))
	})
	oDec := reading(func(r io.Reader) (*zstd.Reader, error) { return zstd.NewReader(r), nil })
	kLevels := []struct {
		name  string
		level kzstd.EncoderLevel
	}{
		{"fastest=fastest", kzstd.SpeedFastest}, {"default=default", kzstd.SpeedDefault},
		{"better=better", kzstd.SpeedBetterCompression}, {"max=best", kzstd.SpeedBestCompression},
	}
	var settings, shots []setting
	for _, k := range kLevels {
		settings = append(settings, setting{k.name, theirs(k.level, 1)})
		shots = append(shots, setting{k.name, buffered(func(dst, src []byte) ([]byte, error) {
			e, err := sharedZstd(k.level)
			if err != nil {
				return nil, err
			}
			return e.EncodeAll(src, dst), nil
		})})
	}
	rows := codec{
		group: "zstd", levels: levels, dec: oDec,
		ours:    func(l string) func() encoder { return ours(number(l)) },
		peers:   []peer{{impl: "klauspost", asm: true, settings: settings, dec: kDec}},
		sources: []setting{{"klauspost-default", theirs(kzstd.SpeedDefault, 1)}, {"ours-3", ours(3)}},
	}.rows()

	// The one-shot rows stop at level 12: no setting of klauspost's needs a
	// higher one to be matched.
	var kd *kzstd.Decoder
	rows = append(rows, codec{
		group: "zstd-oneshot", levels: append(levels[:4:4], numbers(1, 12)...),
		ours: func(l string) func() encoder {
			return buffered(func(dst, src []byte) ([]byte, error) { return zstd.Compress(dst, src, number(l)) })
		},
		dec: whole(func(dst, src []byte) ([]byte, error) { return zstd.Decompress(dst, src) }),
		peers: []peer{{impl: "klauspost", asm: true, settings: shots, dec: whole(func(dst, src []byte) ([]byte, error) {
			if kd == nil {
				var err error
				if kd, err = kzstd.NewReader(nil, kzstd.WithDecoderConcurrency(1)); err != nil {
					return nil, err
				}
			}
			return kd.DecodeAll(src, dst)
		})}},
		sources: []setting{{"klauspost-default", theirs(kzstd.SpeedDefault, 1)}},
	}.rows()...)

	workers := runtime.NumCPU()
	var par []row
	for _, l := range []int{1, 3, 7, 11} {
		par = append(par, compressRow("zstd", "ours", strconv.Itoa(l), ours(l, zstd.WithJobSize(zstd.AutoJobSize)), kDec))
	}
	for _, k := range kLevels {
		r := compressRow("zstd", "klauspost", k.name, theirs(k.level, workers), oDec)
		r.asm = true
		par = append(par, r)
	}
	for i := range par {
		par[i].parallel = true
	}
	return append(rows, par...)
}

var zstdEncoders = map[kzstd.EncoderLevel]*kzstd.Encoder{}

func sharedZstd(l kzstd.EncoderLevel) (*kzstd.Encoder, error) {
	if e := zstdEncoders[l]; e != nil {
		return e, nil
	}
	e, err := kzstd.NewWriter(nil, kzstd.WithEncoderLevel(l), kzstd.WithEncoderConcurrency(1))
	zstdEncoders[l] = e
	return e, err
}

func lz4Rows() []row {
	theirs := func(l plz4.CompressionLevel) func() encoder {
		return writing(func(w io.Writer) (*plz4.Writer, error) {
			z := plz4.NewWriter(w)
			return z, z.Apply(plz4.CompressionLevelOption(l), plz4.ConcurrencyOption(1))
		})
	}
	return codec{
		group: "lz4", levels: append([]string{"fast8", "fast4", "fast1"}, numbers(1, lz4.MaxLevel)...),
		ours: func(l string) func() encoder {
			return writing(func(w io.Writer) (*lz4.Writer, error) { return lz4.NewWriter(w, number(l)) })
		},
		dec: reading(func(r io.Reader) (*lz4.Reader, error) { return lz4.NewReader(r), nil }),
		peers: []peer{{
			impl: "pierrec", asm: true,
			settings: []setting{{"fastest+default=fast", theirs(plz4.Fast)}, {"max=9", theirs(plz4.Level9)}},
			dec: reading(func(r io.Reader) (*plz4.Reader, error) {
				z := plz4.NewReader(r)
				return z, z.Apply(plz4.ConcurrencyOption(1))
			}),
		}},
		sources: []setting{{"pierrec-fast", theirs(plz4.Fast)}, {"pierrec-9", theirs(plz4.Level9)}},
	}.rows()
}

func brotliRows() []row {
	andy := func(q int) func() encoder {
		return writing(func(w io.Writer) (*abrotli.Writer, error) { return abrotli.NewWriterLevel(w, q), nil })
	}
	br := func(q int) func() encoder {
		return writing(func(w io.Writer) (*brrr.Writer, error) { return brrr.NewWriter(w, q) })
	}
	settings := func(o func(int) func() encoder) []setting {
		return []setting{{"fastest=0", o(0)}, {"default=6", o(6)}, {"max=11", o(11)}}
	}
	return codec{
		group: "brotli", levels: numbers(brotli.MinQuality, brotli.MaxQuality),
		ours: func(l string) func() encoder {
			return writing(func(w io.Writer) (*brotli.Writer, error) { return brotli.NewWriter(w, number(l)) })
		},
		dec: reading(func(r io.Reader) (*brotli.Reader, error) { return brotli.NewReader(r), nil }),
		peers: []peer{
			{impl: "andybalholm", settings: settings(andy), dec: reading(func(r io.Reader) (*abrotli.Reader, error) { return abrotli.NewReader(r), nil })},
			{impl: "brrr", asm: true, settings: settings(br), dec: reading(func(r io.Reader) (*brrr.Reader, error) { return brrr.NewReader(r), nil })},
		},
		sources: []setting{{"andybalholm-6", andy(6)}},
	}.rows()
}

func lzmaRows() []row {
	// ulikunitz/xz has no levels: its dictionary size is varied. Its other
	// setting, the binary tree match finder, ran at some tens of kilobytes a
	// second on the sample, too slow to time on the corpus.
	type variant struct {
		name string
		dict int
	}
	variants := []variant{
		{"fastest=dict64k", 64 << 10},
		{"default=default", 0},
		{"max=dict64m", 64 << 20},
	}
	var lzmaSet, xzSet, lzipSet []setting
	for _, v := range variants {
		lzmaSet = append(lzmaSet, setting{v.name, writing(func(w io.Writer) (*ulzma.Writer, error) {
			return ulzma.WriterConfig{DictCap: v.dict}.NewWriter(w)
		})})
		xzSet = append(xzSet, setting{v.name, writing(func(w io.Writer) (*uxz.Writer, error) {
			return uxz.WriterConfig{DictCap: v.dict}.NewWriter(w)
		})})
	}
	for _, v := range []struct {
		name string
		dict uint32
	}{{"fastest=dict64k", 64 << 10}, {"default=default", slzip.DefaultDictSize}, {"max=dict64m", 64 << 20}} {
		lzipSet = append(lzipSet, setting{v.name, writing(func(w io.Writer) (*slzip.Writer, error) {
			return slzip.NewWriterOptions(w, &slzip.WriterOptions{DictSize: v.dict})
		})})
	}

	oursLzma := func(l int) func() encoder {
		return writing(func(w io.Writer) (*lzma.Writer, error) { return lzma.NewWriter(w, l) })
	}
	oursXz := func(l int, opts ...xz.WriterOption) func() encoder {
		return writing(func(w io.Writer) (*xz.Writer, error) { return xz.NewWriter(w, l, opts...) })
	}
	oursLzip := func(l int) func() encoder {
		return writing(func(w io.Writer) (*lzip.Writer, error) { return lzip.NewWriter(w, l) })
	}
	oursXzDec := reading(func(r io.Reader) (*xz.Reader, error) { return xz.NewReader(r), nil })
	ulikunitzXz := reading(func(r io.Reader) (*uxz.Reader, error) { return uxz.NewReader(r) })

	rows := codec{
		group: "lzma", levels: numbers(0, 9),
		ours: func(l string) func() encoder { return oursLzma(number(l)) },
		dec:  reading(func(r io.Reader) (*lzma.Reader, error) { return lzma.NewReader(r), nil }),
		peers: []peer{{impl: "ulikunitz", settings: lzmaSet,
			dec: reading(func(r io.Reader) (*ulzma.Reader, error) { return ulzma.NewReader(r) })}},
		sources: []setting{lzmaSet[1], {"ours-6", oursLzma(6)}},
	}.rows()
	rows = append(rows, codec{
		group: "xz", levels: numbers(0, 9),
		ours: func(l string) func() encoder { return oursXz(number(l)) },
		dec:  oursXzDec,
		peers: []peer{
			{impl: "ulikunitz", settings: xzSet, dec: ulikunitzXz},
			{impl: "therootcompany", dec: reading(func(r io.Reader) (*rxz.Reader, error) { return rxz.NewReader(r, 0) })},
		},
		sources: []setting{xzSet[1], {"ours-6", oursXz(6)}},
	}.rows()...)
	rows = append(rows, codec{
		group: "lzip", levels: numbers(0, 9),
		ours: func(l string) func() encoder { return oursLzip(number(l)) },
		dec:  reading(func(r io.Reader) (*lzip.Reader, error) { return lzip.NewReader(r), nil }),
		peers: []peer{{impl: "sorairolake", settings: lzipSet,
			dec: reading(func(r io.Reader) (*slzip.Reader, error) { return slzip.NewReader(r) })}},
		sources: []setting{lzipSet[1], {"ours-6", oursLzip(6)}},
	}.rows()...)
	// Neither competitor compresses in parallel: ours alone, to set beside its
	// single-threaded rows.
	for _, l := range []int{1, 6, 9} {
		r := compressRow("xz", "ours", strconv.Itoa(l), oursXz(l, xz.WithLZMA(lzma.WithJobSize(8<<20))), ulikunitzXz)
		r.parallel = true
		rows = append(rows, r)
	}
	// The names of the decode sources say which library wrote them.
	for i := range rows {
		if r := &rows[i]; r.op == "decompress" && r.level == "default=default" {
			r.level = map[string]string{"lzma": "ulikunitz-default", "xz": "ulikunitz-default", "lzip": "sorairolake-default"}[r.group]
		}
	}
	return rows
}

func bzip2Rows() []row {
	dsnet := func(l int) func() encoder {
		return writing(func(w io.Writer) (*dbzip2.Writer, error) {
			return dbzip2.NewWriter(w, &dbzip2.WriterConfig{Level: l})
		})
	}
	return codec{
		group: "bzip2", levels: numbers(bzip2.BestSpeed, bzip2.BestCompression),
		ours: func(l string) func() encoder {
			return writing(func(w io.Writer) (*bzip2.Writer, error) { return bzip2.NewWriter(w, number(l)) })
		},
		dec: reading(func(r io.Reader) (*bzip2.Reader, error) { return bzip2.NewReader(r), nil }),
		peers: []peer{
			{impl: "dsnet", settings: []setting{{"fastest=1", dsnet(1)}, {"default=6", dsnet(6)}, {"max=9", dsnet(9)}},
				dec: reading(func(r io.Reader) (*dbzip2.Reader, error) { return dbzip2.NewReader(r, nil) })},
			{impl: "std", dec: reading(func(r io.Reader) (io.Reader, error) { return stdbzip2.NewReader(r), nil })},
		},
		sources: []setting{{"dsnet-9", dsnet(9)}},
	}.rows()
}

func deflate64Rows() []row {
	ours := func(l int) func() encoder {
		return writing(func(w io.Writer) (*deflate64.Writer, error) { return deflate64.NewWriter(w, l) })
	}
	// No Go library compresses Deflate64.
	rows := codec{
		group: "deflate64", levels: numbers(0, 9),
		ours: func(l string) func() encoder { return ours(number(l)) },
		dec:  reading(func(r io.Reader) (*deflate64.Reader, error) { return deflate64.NewReader(r), nil }),
		peers: []peer{{impl: "saranrapjs",
			dec: reading(func(r io.Reader) (io.ReadCloser, error) { return sdeflate64.NewReader(r), nil })}},
		sources: []setting{{"ours-6", ours(6)}},
	}.rows()
	for _, r := range rows {
		if r.impl == "ours" && r.op == "compress" {
			rows = append(rows, csharpRow(r, "level="+r.level, "deflate64-compress", arg("level", r.level)))
		}
	}
	return rows
}

func ppmdRows() []row {
	return append(ppmdVariant("ppmd", "ppmdh", ppmd.VariantH), ppmdVariant("ppmd-i", "ppmdi", ppmd.VariantI)...)
}

// ppmdVariant returns the rows of one variant: H as in 7z, I as in zip.
func ppmdVariant(group, kind string, v ppmd.Variant) []row {
	ours := func(l int) func() encoder {
		return writing(func(w io.Writer) (*ppmd.Writer, error) { return ppmd.NewWriter(w, ppmd.LevelParams(v, l)) })
	}
	dec := func(p ppmd.Params) func() decoder {
		return func() decoder {
			buf := make([]byte, 64<<10)
			return func(dst io.Writer, src []byte, size int) error {
				r, err := ppmd.NewReader(bytes.NewReader(src), p, int64(size))
				if err != nil {
					return err
				}
				_, err = io.CopyBuffer(dst, r, buf)
				return err
			}
		}
	}
	// Both libraries are given the same order, memory and restore method.
	settings := func(p ppmd.Params) []string {
		return []string{arg("order", p.Order), arg("memory", p.Memory), arg("restore", int(p.Restore))}
	}
	// No other Go library compresses PPMd, and the one decoder reads variant H
	// only, with the parameters of the stream. Ours is checked at each level by
	// our own decoder with that level's parameters, and at the source's level by
	// theirs as well.
	var rows []row
	for _, l := range numbers(1, 9) {
		p := ppmd.LevelParams(v, number(l))
		r := compressRow(group, "ours", l, ours(number(l)), dec(p))
		rows = append(rows, r, csharpRow(r, "level="+l, kind+"-compress", settings(p)...))
	}
	p := ppmd.LevelParams(v, 5)
	read := decompressRow(group, "ours", "ours-5", ours(5), dec(p))
	rows = append(rows, read, csharpRow(read, "", kind+"-decompress", settings(p)...))
	if v == ppmd.VariantH {
		rows = append(rows, decompressRow(group, "stangelandcl", "ours-5", ours(5), func() decoder {
			return func(dst io.Writer, src []byte, size int) error {
				r, err := sppmd.NewH7zReader(bytes.NewReader(src), p.Order, int(p.Memory), size)
				if err != nil {
					return err
				}
				_, err = io.CopyBuffer(dst, &r, make([]byte, 64<<10))
				return err
			}
		}))
	}
	return rows
}

const lzxWindowBits = 21

// cabLZX compresses with the tool BENCH_LZXTOOL, which is run as a program of
// its own, and returns the LZX stream of the cabinet it writes.
func cabLZX() encoder {
	return func(dst io.Writer, in *input) error {
		tool := os.Getenv("BENCH_LZXTOOL")
		if tool == "" {
			return errNoTool
		}
		dir, err := os.MkdirTemp("", "bench-lzx")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if err := os.WriteFile(filepath.Join(dir, "in"), in.data, 0o644); err != nil {
			return err
		}
		cmd := exec.Command(tool, "n", "-m", "LZX:"+strconv.Itoa(lzxWindowBits), "out.cab", "in")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return errors.New("lzx tool: " + err.Error() + ": " + string(out))
		}
		cab, err := os.ReadFile(filepath.Join(dir, "out.cab"))
		if err != nil {
			return err
		}
		raw, sizes, err := cabData(cab)
		if err != nil {
			return err
		}
		// The source is the stream, the size of each data block and
		// their number, so that no decoder has to take it apart while timed.
		for _, n := range sizes {
			raw = binary.LittleEndian.AppendUint16(raw, n)
		}
		raw = binary.LittleEndian.AppendUint32(raw, uint32(len(sizes)))
		_, err = dst.Write(raw)
		return err
	}
}

// cabData joins the data blocks of a cabinet of one folder and no reserved
// areas (MS-CAB 2.2 CFHEADER, 2.3 CFFOLDER, 2.4 CFDATA).
func cabData(cab []byte) (raw []byte, sizes []uint16, err error) {
	le := binary.LittleEndian
	if len(cab) < 44 || string(cab[:4]) != "MSCF" || le.Uint16(cab[26:]) != 1 || le.Uint16(cab[30:]) != 0 {
		return nil, nil, errors.New("not a plain one-folder cabinet")
	}
	pos := int(le.Uint32(cab[36:]))
	for range le.Uint16(cab[40:]) {
		if pos+8 > len(cab) || pos+8+int(le.Uint16(cab[pos+4:])) > len(cab) {
			return nil, nil, errors.New("cut cabinet")
		}
		n := int(le.Uint16(cab[pos+4:]))
		raw = append(raw, cab[pos+8:pos+8+n]...)
		pos += 8 + n
		sizes = append(sizes, uint16(n))
	}
	return raw, sizes, nil
}

// lzxStream takes the source apart: the stream and the block sizes, neither
// copied.
func lzxStream(src []byte) (raw, sizes []byte) {
	n := int(binary.LittleEndian.Uint32(src[len(src)-4:]))
	return src[:len(src)-4-2*n], src[len(src)-4-2*n : len(src)-4]
}

func lzxRows() []row {
	source := func() encoder { return cabLZX() }
	ours := func() decoder {
		var buf []byte
		return func(dst io.Writer, src []byte, size int) error {
			raw, _ := lzxStream(src)
			out, err := lzx.Decompress(buf[:0], raw, lzxWindowBits, size)
			if err != nil {
				return err
			}
			buf = out
			_, err = dst.Write(out)
			return err
		}
	}
	// kentalee/go-lzx is given the blocks one by one, as its documentation
	// says a container does.
	chunked := func() decoder {
		var out [klzx.FrameSize]byte
		return func(dst io.Writer, src []byte, size int) error {
			d, err := klzx.NewChunkDecoder(klzx.Config{WindowBits: lzxWindowBits})
			if err != nil {
				return err
			}
			raw, sizes := lzxStream(src)
			for at := 0; len(sizes) > 0 && size > 0; sizes = sizes[2:] {
				n := int(binary.LittleEndian.Uint16(sizes))
				k := min(size, len(out))
				if err := d.DecodeInto(raw[at:at+n], out[:k]); err != nil {
					return err
				}
				if _, err := dst.Write(out[:k]); err != nil {
					return err
				}
				at += n
				size -= k
			}
			return nil
		}
	}
	read := decompressRow("lzx", "ours", "lzxc-21", source, ours)
	return []row{
		read,
		decompressRow("lzx", "kentalee", "lzxc-21", source, chunked),
		csharpRow(read, "", "lzx-decompress", arg("window", lzxWindowBits)),
	}
}
