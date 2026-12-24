package cab_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"recursiveai.org/go/onearchive/cab"
)

func text(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte("the quick brown fox "[i%20] + byte(i/7000))
	}
	return b
}

// sample holds one folder of each decodable method, three files in each.
func sample() (data []byte, want map[string][]byte) {
	content := text(80000)
	chunks := [][]byte{content[:32768], content[32768:65536], content[65536:]}
	z := folder{method: 1}
	for _, c := range chunks {
		z.blocks = append(z.blocks, mszip(c))
	}
	x := folder{method: 3 | 15<<8, blocks: []block{lzxFrame(content[:32768], true)}}
	x.blocks = append(x.blocks, lzxFrame(content[32768:40000], false))
	folders := []folder{stored(content, 30000), z, x}
	want = map[string][]byte{}
	var files []file
	for i, total := range []int{80000, 80000, 40000} {
		at := 0
		for j, size := range []int{5, total - 20005, 20000} {
			name := string(rune('a'+i)) + `\` + string(rune('0'+j))
			files = append(files, file{name: name, folder: uint16(i), offset: at, size: size})
			want[string(rune('a'+i))+"/"+string(rune('0'+j))] = content[at : at+size]
			at += size
		}
	}
	return build(folders, files), want
}

func entries(t *testing.T, r *cab.Reader) (list []*cab.Entry) {
	t.Helper()
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, e)
	}
	return list
}

func TestRead(t *testing.T) {
	data, want := sample()
	r, err := cab.OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	list := entries(t, r)
	if len(list) != len(want) {
		t.Fatalf("%d entries", len(list))
	}
	read := func(e *cab.Entry) {
		got, err := e.Append([]byte(">"))
		if err != nil || !bytes.Equal(got[1:], want[e.Name]) {
			t.Errorf("%s: Append gave %d bytes, %v", e.Name, len(got)-1, err)
		}
		rc, err := e.Open()
		if err != nil {
			t.Error(err)
			return
		}
		defer rc.Close()
		got, err = io.ReadAll(rc)
		if err != nil || !bytes.Equal(got, want[e.Name]) {
			t.Errorf("%s: Read gave %d bytes, %v", e.Name, len(got), err)
		}
	}
	for _, e := range list {
		read(e)
	}
	for i := len(list) - 1; i >= 0; i-- {
		read(list[i])
	}
	var wg sync.WaitGroup
	for _, e := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			read(e)
		}()
	}
	wg.Wait()
}

func TestMSZIPHistory(t *testing.T) {
	// The second block is a match into the first, after a short first block and
	// again two blocks later.
	f := folder{method: 1, blocks: []block{mszip([]byte("0123456789")), repeat(), mszip([]byte("abc")), repeat()}}
	r, err := cab.OpenBytes(build([]folder{f}, []file{{name: "f", size: 33}}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := entries(t, r)[0].Append(nil)
	if want := "012345678901234567" + "89abc3456789abc"; err != nil || string(got) != want {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestEntryFields(t *testing.T) {
	files := []file{
		{name: "caf\xe9", attributes: 0x01 | 0x40},
		{name: "caf\xc3\xa9\xff", attributes: 0x80 | 0x20},
	}
	r, err := cab.OpenBytes(build([]folder{stored([]byte("x"), 1)}, files))
	if err != nil {
		t.Fatal(err)
	}
	list := entries(t, r)
	if e := list[0]; e.Name != "café" || e.Mode() != 0o555 || e.Modified.Format("2006-01-02 15:04:05") != "2025-01-01 12:00:00" {
		t.Errorf("%q %v %v", e.Name, e.Mode(), e.Modified)
	}
	if e := list[1]; e.Name != "café\ufffd" || e.Mode() != 0o644 || string(e.RawName) != files[1].name {
		t.Errorf("%q %v", e.Name, e.Mode())
	}
	r, _ = cab.OpenBytes(build([]folder{stored([]byte("x"), 1)}, files),
		cab.WithNameDecoder(func(b []byte) string { return "decoded" }))
	if list := entries(t, r); list[0].Name != "decoded" || list[1].Name == "decoded" {
		t.Errorf("%q %q", list[0].Name, list[1].Name)
	}
}

func TestContinuedAndUnsupported(t *testing.T) {
	quantum := folder{method: 2, blocks: []block{{[]byte("q"), 1}}}
	split := folder{blocks: []block{{[]byte("ab"), 0}}}
	data := build([]folder{quantum, split}, []file{
		{name: "quantum", size: 1},
		{name: "split", folder: 1, size: 2},
		{name: "prev", folder: 0xFFFD, size: 1 << 20},
		{name: "next", folder: 0xFFFE, size: 1},
		{name: "both", folder: 0xFFFF, size: 1},
	})
	r, err := cab.OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries(t, r) {
		if _, err := e.Append(nil); !errors.Is(err, cab.ErrUnsupported) {
			t.Errorf("%s: %v", e.Name, err)
		}
	}
}

// read opens data and reads every file.
func read(data []byte, opts ...cab.ReaderOption) error {
	r, err := cab.OpenBytes(data, opts...)
	if err != nil {
		return err
	}
	for e := range r.Entries() {
		if _, err := e.Append(nil); err != nil {
			return err
		}
	}
	return nil
}

func TestDamage(t *testing.T) {
	data, _ := sample()
	for _, n := range []int{0, 35, 40, 60, 100, len(data) / 2, len(data) - 1} {
		if err := read(data[:n]); !errors.Is(err, cab.ErrFormat) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut to %d: %v", n, err)
		}
	}
	bad := bytes.Clone(data)
	bad[len(bad)-1] ^= 1
	if err := read(bad); !errors.Is(err, cab.ErrChecksum) {
		t.Errorf("damaged block: %v", err)
	}
	if err := read(bad, cab.WithoutChecksum()); err != nil {
		t.Errorf("without checksum: %v", err)
	}
	for name, f := range map[string]folder{
		"no CK":        {method: 1, blocks: []block{{[]byte("XX\x03\x00"), 1}}},
		"more content": {method: 1, blocks: []block{{mszip([]byte("abc")).data, 2}}},
		"less content": {method: 1, blocks: []block{{mszip([]byte("a")).data, 2}}},
		"too large":    {blocks: []block{{[]byte("ab"), 40000}}},
		"sizes differ": {blocks: []block{{[]byte("ab"), 3}}},
		"short folder": {blocks: []block{{[]byte("a"), 1}}},
		"short LZX":    {method: 3 | 15<<8, blocks: []block{lzxFrame([]byte("ab"), true), lzxFrame([]byte("ab"), false)}},
		"no history":   {method: 1, blocks: []block{repeat()}},
	} {
		if err := read(build([]folder{f}, []file{{name: "f", size: 2}})); !errors.Is(err, cab.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, f := range map[string]file{
		"folder index": {name: "f", folder: 1},
		"past folder":  {name: "f", offset: 32768, size: 1},
		"long name":    {name: strings.Repeat("n", 300)},
	} {
		if _, err := cab.OpenBytes(build([]folder{stored([]byte("a"), 1)}, []file{f})); !errors.Is(err, cab.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLimits(t *testing.T) {
	data, _ := sample()
	for name, limits := range map[string]cab.Limits{
		"MaxEntries":    {MaxEntries: 8},
		"MaxEntrySize":  {MaxEntrySize: 100},
		"MaxTotalSize":  {MaxTotalSize: 199999},
		"MaxNameLength": {MaxNameLength: 2},
		"MaxNameDepth":  {MaxNameDepth: 1},
		"MaxWindowSize": {MaxWindowSize: 1 << 14},
		"MaxMemory":     {MaxMemory: 1 << 14},
	} {
		err := read(data, cab.WithLimits(limits))
		var limit *cab.LimitError
		if !errors.As(err, &limit) || limit.Limit != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	zeros := folder{method: 1}
	for range 1100 {
		zeros.blocks = append(zeros.blocks, mszip(make([]byte, 32768)))
	}
	bomb := build([]folder{zeros}, []file{{name: "f", size: 1100 * 32768}})
	var limit *cab.LimitError
	if err := read(bomb, cab.WithLimits(cab.Limits{MaxExpansionRatio: 100})); !errors.As(err, &limit) || limit.Limit != "MaxExpansionRatio" {
		t.Errorf("ratio: %v", err)
	}
}

func TestContextAndClose(t *testing.T) {
	data, _ := sample()
	path := filepath.Join(t.TempDir(), "a.cab")
	if err := os.WriteFile(path, data, 0o666); err != nil {
		t.Fatal(err)
	}
	r, err := cab.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e := entries(t, r)[1]
	ctx, cancel := context.WithCancel(context.Background())
	rc, err := e.OpenContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := rc.Read(make([]byte, 1)); err != context.Canceled {
		t.Errorf("Read: %v", err)
	}
	if _, err := e.AppendContext(ctx, nil); err != context.Canceled {
		t.Errorf("Append: %v", err)
	}
	if _, err := cab.NewReaderContext(ctx, bytes.NewReader(data), int64(len(data))); err != context.Canceled {
		t.Errorf("NewReader: %v", err)
	}
	rc.Close()
	if _, err := rc.Read(make([]byte, 1)); err != fs.ErrClosed {
		t.Errorf("after Close: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Append(nil); !errors.Is(err, os.ErrClosed) {
		t.Errorf("after the Reader is closed: %v", err)
	}

	// Close leaves a caller's source alone.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, _ = cab.NewReader(f, int64(len(data)))
	r.Close()
	if _, err := entries(t, r)[0].Append(nil); err != nil {
		t.Errorf("caller's source: %v", err)
	}
}

func FuzzReader(f *testing.F) {
	data, _ := sample()
	f.Add(data)
	small := folder{method: 1, blocks: []block{mszip([]byte("0123456789")), repeat()}}
	f.Add(build([]folder{small}, []file{{name: `d\f`, size: 20}, {name: "n", folder: 0xFFFE, size: 1}}))
	f.Add(build([]folder{{method: 3 | 21<<8, blocks: []block{lzxFrame([]byte("lz"), true)}}}, []file{{name: "x", size: 2}}))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := cab.OpenBytes(data, cab.WithLimits(cab.Limits{MaxTotalSize: 1 << 20, MaxEntries: 100}))
		if err != nil {
			return
		}
		for e := range r.Entries() {
			got, err := e.Append(nil)
			if err == nil && int64(len(got)) != e.Size {
				t.Fatalf("%d bytes of %d", len(got), e.Size)
			}
		}
	})
}

func TestDataReserve(t *testing.T) {
	// One stored block with two reserved bytes, checksummed with the area, as
	// [MS-CAB] 2.4 says, and without it, as cabextract does.
	data := build([]folder{stored([]byte("abcde"), 5)}, []file{{name: "f", size: 5}})
	at := len(data) - 13
	sizes := data[at+4 : at+8]
	with := checksum(checksum(checksum(0, []byte("abcde")), sizes), []byte("RS"))
	without := checksum(checksum(0, []byte("abcde")), sizes)
	// Insert the header's reserve sizes, then the block's reserved bytes.
	out := append(append([]byte{}, data[:36]...), 0, 0, 0, 2)
	out = append(out, data[36:at+8]...)
	out = append(append(out, "RS"...), data[at+8:]...)
	le.PutUint16(out[30:], 4)
	le.PutUint32(out[16:], le.Uint32(out[16:])+4)
	le.PutUint32(out[40:], le.Uint32(out[40:])+4) // the folder's data offset
	for sum, ok := range map[uint32]bool{with: true, without: true, with ^ 1: false} {
		le.PutUint32(out[at+4:], sum)
		if err := read(out); (err == nil) != ok {
			t.Errorf("checksum %#x: %v", sum, err)
		}
	}
}

// A folder is one compressed stream, so MaxTotalSize also bounds what listing
// files out of step with it would make a Reader decompress.
func TestRedecodingIsBounded(t *testing.T) {
	content := text(8 * 32768)
	var whole, back, skip []file
	for i := range 8 {
		n := string(rune('0' + i))
		whole = append(whole, file{name: "w" + n, offset: i * 32768, size: 32768}, file{name: "e" + n})
		back = append(back, file{name: "b" + n, offset: (7 - i) * 32768, size: 1})
		skip = append(skip, file{name: "s" + n, offset: i * 32768, size: 1})
	}
	tiny := []file{{name: "first", size: 1}, {name: "again", size: 1}}
	for _, c := range []struct {
		name  string
		bytes int
		files []file
		limit int64
		at    string // the file refused; none if empty
		sum   int64
	}{
		// Files in order, empty ones between them, cost the first pass alone.
		{"in order", 32768, whole, 8 * 32768, "", 0},
		// 7*32768 to reach the first file, then a pass of 8*32768.
		{"backwards", 32768, back, 300_000, "b1", 7*32768 + max(6*32768, 8*1024)},
		// 32767 bytes skipped to each file.
		{"skipping", 32768, skip, 100_000, "s4", 4 * 32767},
		// The pass back over 200 one-byte blocks counts 1024 bytes for each.
		{"one-byte blocks", 1, tiny, 200_000, "again", 200 * 1024},
	} {
		data := content
		if c.bytes == 1 {
			data = content[:200]
		}
		archive := build([]folder{stored(data, c.bytes)}, c.files)
		_, err := cab.OpenBytes(archive, cab.WithLimits(cab.Limits{MaxTotalSize: c.limit}))
		var limit *cab.LimitError
		switch {
		case c.at == "":
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		case !errors.As(err, &limit) || limit.Limit != "MaxTotalSize" || limit.Entry != c.at || limit.Value != c.sum:
			t.Errorf("%s: %v, want MaxTotalSize at %s with %d", c.name, err, c.at, c.sum)
		}
		if _, err := cab.OpenBytes(archive); err != nil {
			t.Errorf("%s at the default limits: %v", c.name, err)
		}
	}
}
