package bench

import (
	stdtar "archive/tar"
	stdzip "archive/zip"
	"bytes"
	stdflate "compress/flate"
	"errors"
	"io"
	"strconv"

	bsevenzip "github.com/bodgit/sevenzip"
	kflate "github.com/klauspost/compress/flate"
	kzip "github.com/klauspost/compress/zip"
	usevenzip "github.com/unxed/sevenzip"

	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
)

func writeRow(group, impl, level string, enc func() encoder, chk func() decoder) row {
	return row{group: group, op: "write", impl: impl, level: level, enc: enc, dec: chk}
}

func readRow(group, impl, source string, src func() encoder, dec func() decoder) row {
	return row{group: group, op: "read", impl: impl, level: source, src: src, dec: dec}
}

// once wraps an encoder or a decoder that keeps nothing between calls.
func once[T any](f T) func() T { return func() T { return f } }

// drain copies what open returns to dst and closes it.
func drain(dst io.Writer, buf []byte, open func() (io.ReadCloser, error)) error {
	r, err := open()
	if err != nil {
		return err
	}
	_, err = io.CopyBuffer(dst, r, buf)
	return errors.Join(err, r.Close())
}

// memFile is the io.WriteSeeker a 7z writer patches its start header in.
type memFile struct {
	b   []byte
	pos int
}

func (m *memFile) Write(p []byte) (int, error) {
	if n := m.pos + len(p) - len(m.b); n > 0 {
		m.b = append(m.b, make([]byte, n)...)
	}
	copy(m.b[m.pos:], p)
	m.pos += len(p)
	return len(p), nil
}

func (m *memFile) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += int64(m.pos)
	case io.SeekEnd:
		offset += int64(len(m.b))
	}
	if offset < 0 {
		return 0, errors.New("seek before the start")
	}
	m.pos = int(offset)
	return offset, nil
}

// seeking runs write on a seekable buffer that is kept, then copies it to dst.
func seeking(write func(io.WriteSeeker, *input) error) func() encoder {
	return func() encoder {
		var m memFile
		return func(dst io.Writer, in *input) error {
			if need := len(in.data) + len(in.data)/8 + 1<<16; cap(m.b) < need {
				m.b = make([]byte, 0, need)
			}
			m.b, m.pos = m.b[:0], 0
			if err := write(&m, in); err != nil {
				return err
			}
			_, err := dst.Write(m.b)
			return err
		}
	}
}

func containerRows() []row {
	return append(append(zipRows(), tarRows()...), sevenZipRows()...)
}

// pooled is a Deflate compressor that a zip writer of another library reuses
// from entry to entry.
type pooled[W interface {
	io.WriteCloser
	Reset(io.Writer)
}] struct {
	w    W
	made bool
}

func (p *pooled[W]) get(dst io.Writer, open func(io.Writer) (W, error)) (io.WriteCloser, error) {
	if p.made {
		p.w.Reset(dst)
		return p.w, nil
	}
	w, err := open(dst)
	p.w, p.made = w, err == nil
	return w, err
}

func zipRows() []row {
	ours := func(level int) func() encoder {
		return once[encoder](func(dst io.Writer, in *input) error {
			w := zip.NewWriter(dst, zip.WithLevel(level))
			for _, f := range in.files {
				e, err := w.Create(&zip.Header{Name: f.name, Method: zip.Deflate})
				if err != nil {
					return err
				}
				if _, err := e.Write(f.data); err != nil {
					return err
				}
			}
			return w.Close()
		})
	}
	// A level of -1 leaves each library's own compressor in place.
	std := func(level int) func() encoder {
		return func() encoder {
			var p pooled[*stdflate.Writer]
			return func(dst io.Writer, in *input) error {
				w := stdzip.NewWriter(dst)
				if level >= 0 {
					w.RegisterCompressor(stdzip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
						return p.get(out, func(o io.Writer) (*stdflate.Writer, error) { return stdflate.NewWriter(o, level) })
					})
				}
				for _, f := range in.files {
					e, err := w.CreateHeader(&stdzip.FileHeader{Name: f.name, Method: stdzip.Deflate})
					if err != nil {
						return err
					}
					if _, err := e.Write(f.data); err != nil {
						return err
					}
				}
				return w.Close()
			}
		}
	}
	klaus := func(level int) func() encoder {
		return func() encoder {
			var p pooled[*kflate.Writer]
			return func(dst io.Writer, in *input) error {
				w := kzip.NewWriter(dst)
				if level >= 0 {
					w.RegisterCompressor(kzip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
						return p.get(out, func(o io.Writer) (*kflate.Writer, error) { return kflate.NewWriter(o, level) })
					})
				}
				for _, f := range in.files {
					e, err := w.CreateHeader(&kzip.FileHeader{Name: f.name, Method: kzip.Deflate})
					if err != nil {
						return err
					}
					if _, err := e.Write(f.data); err != nil {
						return err
					}
				}
				return w.Close()
			}
		}
	}
	oursDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := zip.OpenBytes(src)
			if err != nil {
				return err
			}
			for e, err := range r.Entries() {
				if err != nil {
					return err
				}
				if err := drain(dst, buf, e.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	stdDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := stdzip.NewReader(bytes.NewReader(src), int64(len(src)))
			if err != nil {
				return err
			}
			for _, f := range r.File {
				if err := drain(dst, buf, f.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	klausDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := kzip.NewReader(bytes.NewReader(src), int64(len(src)))
			if err != nil {
				return err
			}
			for _, f := range r.File {
				if err := drain(dst, buf, f.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	var rows []row
	for l := 1; l <= 9; l++ {
		rows = append(rows, writeRow("zip", "ours", strconv.Itoa(l), ours(l), stdDec))
	}
	for _, s := range []struct {
		name  string
		level int
	}{{"fastest=1", 1}, {"default=default", -1}, {"max=9", 9}} {
		k := writeRow("zip", "klauspost", s.name, klaus(s.level), oursDec)
		k.asm = true
		rows = append(rows, k, writeRow("zip", "std", s.name, std(s.level), oursDec))
	}
	source := std(-1)
	k := readRow("zip", "klauspost", "std-default", source, klausDec)
	k.asm = true
	return append(rows,
		readRow("zip", "ours", "std-default", source, oursDec),
		k,
		readRow("zip", "std", "std-default", source, stdDec))
}

func tarRows() []row {
	ours := once[encoder](func(dst io.Writer, in *input) error {
		w := tar.NewWriter(dst)
		for _, f := range in.files {
			e, err := w.Create(&tar.Header{Name: f.name, Size: int64(len(f.data))})
			if err != nil {
				return err
			}
			if _, err := e.Write(f.data); err != nil {
				return err
			}
		}
		return w.Close()
	})
	std := once[encoder](func(dst io.Writer, in *input) error {
		w := stdtar.NewWriter(dst)
		for _, f := range in.files {
			if err := w.WriteHeader(&stdtar.Header{Name: f.name, Size: int64(len(f.data)), Mode: 0o644}); err != nil {
				return err
			}
			if _, err := w.Write(f.data); err != nil {
				return err
			}
		}
		return w.Close()
	})
	oursDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r := tar.NewReader(bytes.NewReader(src))
			for {
				e, err := r.Next()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
				if err := drain(dst, buf, e.Open); err != nil {
					return err
				}
			}
		}
	}
	stdDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r := stdtar.NewReader(bytes.NewReader(src))
			for {
				_, err := r.Next()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
				if _, err := io.CopyBuffer(dst, r, buf); err != nil {
					return err
				}
			}
		}
	}
	return []row{
		writeRow("tar", "ours", "1", ours, stdDec),
		writeRow("tar", "std", "default=default", std, oursDec),
		readRow("tar", "ours", "std-default", std, oursDec),
		readRow("tar", "std", "std-default", std, stdDec),
	}
}

func sevenZipRows() []row {
	ours := func(level int) func() encoder {
		return seeking(func(ws io.WriteSeeker, in *input) error {
			w := sevenzip.NewWriter(ws, sevenzip.WithLevel(level))
			for _, f := range in.files {
				if err := w.Add(&sevenzip.Header{Name: f.name, Size: int64(len(f.data))}, f.data); err != nil {
					return err
				}
			}
			return w.Close()
		})
	}
	unxed := seeking(func(ws io.WriteSeeker, in *input) error {
		w, err := usevenzip.NewWriter(ws, usevenzip.WithConcurrency(1), usevenzip.WithSolid(true))
		if err != nil {
			return err
		}
		for _, f := range in.files {
			e, err := w.Create(f.name)
			if err != nil {
				return err
			}
			if _, err := e.Write(f.data); err != nil {
				return err
			}
			if err := e.Close(); err != nil {
				return err
			}
		}
		return w.Close()
	})
	oursDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := sevenzip.OpenBytes(src)
			if err != nil {
				return err
			}
			for e, err := range r.Entries() {
				if err != nil {
					return err
				}
				if err := drain(dst, buf, e.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	bodgitDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := bsevenzip.NewReader(bytes.NewReader(src), int64(len(src)))
			if err != nil {
				return err
			}
			for _, f := range r.File {
				if err := drain(dst, buf, f.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	unxedDec := func() decoder {
		buf := make([]byte, 64<<10)
		return func(dst io.Writer, src []byte, _ int) error {
			r, err := usevenzip.NewReader(bytes.NewReader(src), int64(len(src)))
			if err != nil {
				return err
			}
			for _, f := range r.File {
				if err := drain(dst, buf, f.Open); err != nil {
					return err
				}
			}
			return nil
		}
	}
	var rows []row
	for l := 1; l <= 9; l++ {
		r := writeRow("7z", "ours", strconv.Itoa(l), ours(l), bodgitDec)
		// The levels of both mean the same dictionary and match finder.
		c := csharpRow(r, "level="+r.level, "7z-write", arg("level", l), arg("block", sevenzip.DefaultSolidBlockSize))
		c.dec = oursDec
		rows = append(rows, r, c)
	}
	w := writeRow("7z", "unxed", "default=default", unxed, oursDec)
	w.asm = true
	rows = append(rows, w)
	for _, s := range []setting{{"ours-5", ours(sevenzip.DefaultLevel)}, {"unxed-default", unxed}} {
		b := readRow("7z", "bodgit", s.name, s.enc, bodgitDec)
		u := readRow("7z", "unxed", s.name, s.enc, unxedDec)
		b.asm, u.asm = true, true
		rows = append(rows, readRow("7z", "ours", s.name, s.enc, oursDec), b, u)
	}
	return rows
}
