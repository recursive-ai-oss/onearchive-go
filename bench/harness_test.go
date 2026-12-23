package bench

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// An encoder compresses (or archives) in to dst. It keeps its state, so that a
// second call reuses it as far as the library allows.
type encoder func(dst io.Writer, in *input) error

// A decoder writes the content of src to dst: the decompressed stream, or the
// contents of an archive's entries one after another. size is the length of
// that content, for the formats whose streams do not say.
type decoder func(dst io.Writer, src []byte, size int) error

// A row is one measurement: an implementation doing one operation at one
// setting.
type row struct {
	group string // codec or container
	op    string // compress, write, decompress or read
	impl  string // "ours" or the competitor
	// level is our level, a competitor's "slot=setting", or for decompress and
	// read the name of the stream that every implementation decodes.
	level    string
	asm      bool // the competitor has assembly: run in the default build too
	parallel bool // uses every core; the other rows run on one

	enc func() encoder // compress, write: the timed operation
	src func() encoder // decompress, read: makes the stream
	dec func() decoder // the timed decoder, or the one that checks enc's output
	// judge replaces dec where enc's output is not a compressed stream: it
	// checks the output and returns the size the row is judged by.
	judge func(out []byte, in *input) (int, error)
	// csharp, on a row of the C# library, is what its program is told to run.
	csharp []string
}

func (r row) name() string {
	group := r.group
	if r.parallel {
		group += "-parallel"
	}
	return group + "/" + r.op + "/" + r.impl + "/" + r.level
}

func (r row) encodes() bool { return r.op != "decompress" && r.op != "read" }

// registry returns every row, ours and theirs alternating within each group and
// operation, so that a pass over them does not time one side first and the
// other minutes later.
func registry() []row {
	var all []row
	for _, set := range [][]row{
		deflateRows(), zstdRows(), lz4Rows(), brotliRows(), lzmaRows(), bzip2Rows(),
		deflate64Rows(), ppmdRows(), lzxRows(), containerRows(), trainRows(),
	} {
		var keys []string
		ours, theirs := map[string][]row{}, map[string][]row{}
		for _, r := range set {
			k := r.group + " " + r.op + fmt.Sprint(r.parallel)
			if ours[k] == nil && theirs[k] == nil {
				keys = append(keys, k)
			}
			if r.impl == "ours" {
				ours[k] = append(ours[k], r)
			} else {
				theirs[k] = append(theirs[k], r)
			}
		}
		for _, k := range keys {
			a, b := ours[k], theirs[k]
			for i := 0; i < max(len(a), len(b)); i++ {
				if i < len(a) {
					all = append(all, a[i])
				}
				if i < len(b) {
					all = append(all, b[i])
				}
			}
		}
	}
	return all
}

// compare is a writer that fails unless it is given exactly want.
type compare struct {
	want []byte
	pos  int
}

func (c *compare) Write(p []byte) (int, error) {
	if len(p) > len(c.want)-c.pos || !bytes.Equal(p, c.want[c.pos:c.pos+len(p)]) {
		return 0, fmt.Errorf("output differs from the input near byte %d", c.pos)
	}
	c.pos += len(p)
	return len(p), nil
}

func check(d decoder, src, want []byte) error {
	c := &compare{want: want}
	if err := d(c, src, len(want)); err != nil {
		return err
	}
	if c.pos != len(want) {
		return fmt.Errorf("%d bytes of output, want %d", c.pos, len(want))
	}
	return nil
}

// count is the sink of a timed decode.
type count struct{ n int }

func (c *count) Write(p []byte) (int, error) { c.n += len(p); return len(p), nil }

var streams = map[string][]byte{}

// stream returns what r.src makes of in, from memory or the cache folder when
// an earlier pass made it.
func stream(r row, in *input) ([]byte, error) {
	sum := sha256.New()
	sum.Write(in.data)
	for _, f := range in.files {
		fmt.Fprintf(sum, "%s %d\n", f.name, len(f.data))
	}
	key := fmt.Sprintf("%s-%s-%x", r.group, r.level, sum.Sum(nil)[:12])
	if s, ok := streams[key]; ok {
		return s, nil
	}
	path := ""
	if dir, id := os.Getenv("BENCH_CACHE"), os.Getenv("BENCH_STREAM_KEY"); dir != "" && id != "" {
		// id names the sources: a changed encoder must not reuse what an earlier
		// one wrote, and the two builds must decode the same stream.
		path = filepath.Join(dir, key+"-"+id)
		if s, err := os.ReadFile(path); err == nil {
			streams[key] = s
			return s, nil
		}
	}
	var buf bytes.Buffer
	if err := r.src()(&buf, in); err != nil {
		return nil, fmt.Errorf("making the stream: %w", err)
	}
	if path != "" {
		if err := writeFile(path, buf.Bytes()); err != nil {
			return nil, err
		}
	}
	streams[key] = buf.Bytes()
	return buf.Bytes(), nil
}

// writeFile replaces path in one step, so that a pass that is stopped leaves no
// cut stream behind.
func writeFile(path string, data []byte) error {
	if err := os.WriteFile(path+".part", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

// A job is a row made ready on an input: warmed up and checked on a small part
// of it, with what the timed operation needs.
type job struct {
	bytes  int          // uncompressed bytes per operation
	run    func() error // the timed operation
	verify func() error // checks the output of the last run
	size   func() int   // compressed size
	timing *timing      // set where run times itself
	close  func()       // releases what the job holds, if anything
}

var errNoTool = errors.New("BENCH_LZXTOOL is not set")

func prepare(r row, full, small *input) (*job, error) {
	if r.csharp != nil {
		return prepareCSharp(r, full, small)
	}
	if r.judge != nil {
		e := r.enc()
		var out bytes.Buffer
		if err := e(&out, small); err != nil {
			return nil, err
		}
		if _, err := r.judge(out.Bytes(), small); err != nil {
			return nil, fmt.Errorf("check before timing: %w", err)
		}
		var size int
		train, _ := samples(full.data)
		return &job{
			bytes: len(train) * sampleSize,
			run:   func() error { out.Reset(); return e(&out, full) },
			verify: func() (err error) {
				size, err = r.judge(out.Bytes(), full)
				return err
			},
			size: func() int { return size },
		}, nil
	}
	if r.encodes() {
		e, d := r.enc(), r.dec()
		var out bytes.Buffer
		if err := e(&out, small); err != nil {
			return nil, err
		}
		if err := check(d, out.Bytes(), small.data); err != nil {
			return nil, fmt.Errorf("check before timing: %w", err)
		}
		out.Reset()
		out.Grow(len(full.data) + len(full.data)/8 + 1<<16)
		return &job{
			bytes:  len(full.data),
			run:    func() error { out.Reset(); return e(&out, full) },
			verify: func() error { return check(d, out.Bytes(), full.data) },
			size:   out.Len,
		}, nil
	}
	smallStream, err := stream(r, small)
	if err != nil {
		return nil, err
	}
	d := r.dec()
	if err := check(d, smallStream, small.data); err != nil {
		return nil, fmt.Errorf("check before timing: %w", err)
	}
	src, err := stream(r, full)
	if err != nil {
		return nil, err
	}
	var n count
	return &job{
		bytes: len(full.data),
		run: func() error {
			n.n = 0
			if err := d(&n, src, len(full.data)); err != nil {
				return err
			}
			if n.n != len(full.data) {
				return fmt.Errorf("%d bytes of output, want %d", n.n, len(full.data))
			}
			return nil
		},
		verify: func() error { return check(d, src, full.data) },
		size:   func() int { return len(src) },
	}, nil
}

func selected() ([]row, error) {
	filter, err := regexp.Compile(os.Getenv("BENCH_FILTER"))
	if err != nil {
		return nil, err
	}
	asmOnly := os.Getenv("BENCH_ASM_ONLY") == "1"
	parallel := os.Getenv("BENCH_PARALLEL")
	csharp := os.Getenv("BENCH_CSHARP") != ""
	var rows []row
	for _, r := range registry() {
		if r.csharp != nil && !csharp {
			continue
		}
		if !filter.MatchString(r.name()) || asmOnly && !r.asm ||
			parallel == "0" && r.parallel || parallel == "1" && !r.parallel {
			continue
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// TestRows checks every row's output on a small input, without timing.
func TestRows(t *testing.T) {
	rows, err := selected()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.name()] {
			t.Errorf("two rows are named %s", r.name())
		}
		seen[r.name()] = true
		t.Run(r.name(), func(t *testing.T) {
			full, small := inputs(t, r.group)
			j, err := prepare(r, full, small)
			if errors.Is(err, errNoTool) {
				t.Skip(err)
			}
			if err == nil && j.close != nil {
				defer j.close()
			}
			if err == nil {
				err = j.run()
			}
			if err == nil {
				err = j.verify()
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Every row belongs to exactly one group of run.sh, so that running the groups
// measures everything once.
func TestGroups(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(script), "<<'END'\n")
	list, _, ok := strings.Cut(list, "\nEND\n")
	if !ok {
		t.Fatal("no group list in run.sh")
	}
	groups := map[string]*regexp.Regexp{}
	for _, l := range strings.Split(list, "\n") {
		f := strings.Fields(l)
		groups[f[0]] = regexp.MustCompile(f[1])
	}
	used := map[string]bool{}
	for _, r := range registry() {
		var in []string
		for name, re := range groups {
			if re.MatchString(r.name()) {
				in = append(in, name)
				used[name] = true
			}
		}
		if len(in) != 1 {
			t.Errorf("%s is in the groups %v", r.name(), in)
		}
	}
	for name := range groups {
		if !used[name] {
			t.Errorf("the group %s has no rows", name)
		}
	}
}

// A wrong byte, a short output and a long one must all fail the check that
// every row depends on.
func TestCheckRejects(t *testing.T) {
	copyAll := func(dst io.Writer, src []byte, _ int) error { _, err := dst.Write(src); return err }
	want := []byte("abcd")
	if err := check(copyAll, want, want); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"abce", "abc", "abcde"} {
		if check(copyAll, []byte(bad), want) == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func BenchmarkRows(b *testing.B) {
	rows, err := selected()
	if err != nil {
		b.Fatal(err)
	}
	for _, r := range rows {
		var j *job // kept while testing raises b.N
		b.Run(r.name(), func(b *testing.B) {
			if j == nil {
				full, small := inputs(b, r.group)
				var err error
				if j, err = prepare(r, full, small); err != nil {
					b.Fatal(err)
				}
			}
			b.SetBytes(int64(j.bytes))
			b.ReportAllocs()
			if j.timing != nil {
				j.timing.elapsed = 0
			}
			b.ResetTimer()
			for range b.N {
				if err := j.run(); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if err := j.verify(); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(j.size()), "outbytes")
			if t := j.timing; t != nil {
				// These take the place of what testing measured here.
				per := t.elapsed / time.Duration(b.N)
				b.ReportMetric(float64(per.Nanoseconds()), "ns/op")
				b.ReportMetric(float64(j.bytes)/1e6/per.Seconds(), "MB/s")
				b.ReportMetric(float64(t.allocated), "B/op")
				b.ReportMetric(0, "allocs/op")
			}
		})
		if j != nil && j.close != nil {
			j.close()
		}
		j = nil
	}
}
