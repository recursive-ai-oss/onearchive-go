package bench

import (
	"bytes"
	"io"

	kdict "github.com/klauspost/compress/dict"
	kzstd "github.com/klauspost/compress/zstd"

	"recursiveai.org/go/onearchive/zstd"
)

const sampleSize = 4 << 10

// samples cuts records out of data: up to 8 MiB to train on, and as many from
// between them to judge the dictionary with.
func samples(data []byte) (train, held [][]byte) {
	n := min(len(data)/(2*sampleSize), (8<<20)/sampleSize)
	stride := len(data) / max(n, 1)
	for i := range n {
		at := i * stride
		train = append(train, data[at:at+sampleSize])
		held = append(held, data[at+stride/2:at+stride/2+sampleSize])
	}
	return train, held
}

// judge compresses each held-out record alone with our encoder at level 3 and
// the dictionary, has klauspost decode it, and returns the total size.
func judge(dictionary []byte, in *input) (int, error) {
	d, err := zstd.ParseDictionary(dictionary)
	if err != nil {
		return 0, err
	}
	kd, err := kzstd.NewReader(nil, kzstd.WithDecoderConcurrency(1), kzstd.WithDecoderDicts(dictionary))
	if err != nil {
		return 0, err
	}
	defer kd.Close()
	_, held := samples(in.data)
	total := 0
	for _, s := range held {
		c, err := zstd.Compress(nil, s, 3, zstd.WithWriterDictionary(d))
		if err != nil {
			return 0, err
		}
		if err := check(whole(func(_, src []byte) ([]byte, error) { return kd.DecodeAll(src, nil) })(), c, s); err != nil {
			return 0, err
		}
		total += len(c)
	}
	return total, nil
}

func trainer(train func([][]byte) ([]byte, error)) func() encoder {
	return once[encoder](func(dst io.Writer, in *input) error {
		s, _ := samples(in.data)
		d, err := train(s)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, bytes.NewReader(d))
		return err
	})
}

func trainRows() []row {
	ours := func(name string, opts ...zstd.TrainOption) row {
		return row{group: "zstd", op: "train", impl: "ours", level: name, judge: judge,
			enc: trainer(func(s [][]byte) ([]byte, error) {
				d, err := zstd.Train(s, opts...)
				if err != nil {
					return nil, err
				}
				return d.Bytes(), nil
			})}
	}
	theirs := func(name string, level kzstd.EncoderLevel) row {
		return row{group: "zstd", op: "train", impl: "klauspost", level: name, asm: true, judge: judge,
			enc: trainer(func(s [][]byte) ([]byte, error) {
				return kdict.BuildZstdDict(s, kdict.Options{MaxDictSize: zstd.DefaultDictionarySize, HashBytes: 6, ZstdLevel: level})
			})}
	}
	search := ours("search")
	fixed := ours("fixed", zstd.WithParameters(zstd.CoverParameters{}))
	// The C# trainer's defaults are ours: FastCover, the same candidates and
	// size. Without a search both take segments of 256 bytes and d-mers of 8.
	csharp := func(r row, level string, optimize bool) row {
		return csharpRow(r, level, "zstd-train", arg("size", zstd.DefaultDictionarySize), arg("record", sampleSize), arg("optimize", optimize))
	}
	return []row{
		search,
		fixed,
		csharp(search, "search=default", true),
		csharp(fixed, "fixed=k256-d8", false),
		theirs("fastest=fastest", kzstd.SpeedFastest),
		theirs("default=default", kzstd.SpeedBestCompression),
	}
}
