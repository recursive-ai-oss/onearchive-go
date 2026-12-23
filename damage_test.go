package onearchive

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/zip"
)

func storedZip(t *testing.T, opts []zip.WriterOption, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b, opts...)
	for _, n := range names {
		must(t, w.Add(&zip.Header{Name: n}, []byte("content of "+n)))
	}
	must(t, w.Close())
	return b.Bytes()
}

// spoil changes one byte of the stored content of the named entry.
func spoil(t *testing.T, b []byte, name string) []byte {
	t.Helper()
	i := bytes.Index(b, []byte("content of "+name))
	if i < 0 {
		t.Fatal("no content of " + name)
	}
	b = bytes.Clone(b)
	b[i] = 'C'
	return b
}

func hasDamage(list []Damage, kind DamageKind, name string) bool {
	return slices.ContainsFunc(list, func(d Damage) bool { return d.Kind == kind && d.Name == name })
}

func fileText(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "-"
	}
	return string(b)
}

// Entries lost with the end of a zip must not pass for a full restore.
func TestCutZipReportsLoss(t *testing.T) {
	b := storedZip(t, nil, "a", "b", "c", "d", "e")
	third := bytes.Index(b, []byte("content of c")) - 31
	a, err := OpenBytes(b[:third], WithRecovery())
	must(t, err)
	target, check := sandbox(t)
	r, err := a.Extract(target)
	if err != nil || r.Extracted != 2 || !hasDamage(r.Damage, DamageDirectory, "") || !hasDamage(a.Damage(), DamageDirectory, "") {
		t.Error(r, a.Damage(), err)
	}
	check()

	sound, err := OpenBytes(b, WithRecovery())
	must(t, err)
	target, _ = sandbox(t)
	if r, err := sound.Extract(target); err != nil || r.Damage != nil || sound.Damage() != nil {
		t.Error(r, err)
	}
}

func TestDamagedZipEntry(t *testing.T) {
	b := spoil(t, storedZip(t, nil, "a", "b", "c"), "b")
	for _, stream := range []bool{false, true} {
		open := func() *Archive {
			var a *Archive
			var err error
			if stream {
				a, err = NewStreamReader(bytes.NewReader(b), WithRecovery())
			} else {
				a, err = OpenBytes(b, WithRecovery())
			}
			must(t, err)
			return a
		}
		a := open()
		target, check := sandbox(t)
		r, err := a.Extract(target)
		if err != nil || r.Extracted != 3 || r.Skipped != 0 || !slices.Equal(r.DamagedNames, []string{"b"}) ||
			fileText(target, "b") != "Content of b" || fileText(target, "c") != "content of c" ||
			!hasDamage(r.Damage, DamageEntry, "b") || !hasDamage(a.Damage(), DamageEntry, "b") {
			t.Error(stream, r, err)
		}
		check()

		target, check = sandbox(t)
		r, err = open().Extract(target, WithDamagedEntries(DamagedSkip))
		if err != nil || r.Extracted != 2 || r.Skipped != 1 || r.Damaged != 1 || r.Bytes != 24 ||
			fileText(target, "b") != "-" || fileText(target, "c") != "content of c" {
			t.Error(stream, r, err)
		}
		check()

		target, _ = sandbox(t)
		r, err = open().Extract(target, WithDamagedEntries(DamagedFail))
		var fe *FormatError
		if !errors.As(err, &fe) || fe.Entry != "b" || !errors.Is(err, ErrChecksum) || r.Damaged != 1 || fileText(target, "b") != "-" {
			t.Error(stream, r, err)
		}
	}

	// Damage found at opening or by an earlier pass is counted once.
	again := recovered(t, b)
	for range 2 {
		target, _ := sandbox(t)
		if r, err := again.Extract(target); err != nil || r.Damaged != 1 || len(r.DamagedNames) != 1 {
			t.Error(r, err)
		}
	}

	// A file that a skipped entry was to replace stays.
	a, err := OpenBytes(b, WithRecovery())
	must(t, err)
	target, _ := sandbox(t)
	must(t, os.WriteFile(filepath.Join(target, "b"), []byte("old"), 0o644))
	_, err = a.Extract(target, WithDamagedEntries(DamagedSkip), WithExisting(ExistingOverwrite))
	if err != nil || fileText(target, "b") != "old" {
		t.Error(fileText(target, "b"), err)
	}

	// What a read has found is still known after another pass.
	for _, err := range a.Entries() {
		must(t, err)
	}
	if !hasDamage(a.Damage(), DamageEntry, "b") {
		t.Error(a.Damage())
	}

	// Without recovery the damage is an error.
	a, err = OpenBytes(b)
	must(t, err)
	target, _ = sandbox(t)
	if _, err := a.Extract(target); !errors.Is(err, ErrChecksum) {
		t.Error(err)
	}
}

func recovered(t *testing.T, b []byte) *Archive {
	t.Helper()
	a, err := OpenBytes(b, WithRecovery())
	must(t, err)
	return a
}

// Encrypted content that fails authentication is never written as recovered.
func TestDamagedEncryptedEntry(t *testing.T) {
	b := storedZip(t, []zip.WriterOption{zip.WithEncryption(zip.AES256, "pw")}, "a")
	b = bytes.Clone(b)
	// The last byte before the central directory is of the authentication code.
	b[bytes.Index(b, []byte("PK\x01\x02"))-1] ^= 1
	a, err := OpenBytes(b, WithRecovery(), WithPassword("pw"))
	must(t, err)
	target, _ := sandbox(t)
	if _, err := a.Extract(target); !errors.Is(err, ErrChecksum) || fileText(target, "a") != "-" {
		t.Error(fileText(target, "a"), err)
	}
}

func TestDamagedZipLink(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	h := &zip.Header{Name: "link"}
	h.SetMode(fs.ModeSymlink | 0o777)
	must(t, w.Add(h, []byte("content of link")), w.Add(&zip.Header{Name: "z"}, []byte("z")), w.Close())
	a, err := OpenBytes(spoil(t, b.Bytes(), "link"), WithRecovery())
	must(t, err)
	target, check := sandbox(t)
	r, err := a.Extract(target)
	if err != nil || r.Extracted != 1 || r.Skipped != 1 || !slices.Equal(r.DamagedNames, []string{"link"}) {
		t.Error(r, err)
	}
	check()
}

func TestCompoundFileDamage(t *testing.T) {
	var b bytes.Buffer
	w := cfb.NewWriter(&b)
	must(t, w.Root().Add("big", make([]byte, 100000)), w.Close())
	a, err := OpenBytes(b.Bytes()[:b.Len()-1000], WithRecovery())
	must(t, err)
	if !slices.ContainsFunc(a.Damage(), func(d Damage) bool { return d.Kind == DamageTruncated }) &&
		!hasDamage(a.Damage(), DamageEntry, "big") {
		t.Error(a.Damage())
	}
}

func TestExtractRefusesOpeningOptions(t *testing.T) {
	a, err := OpenBytes(storedZip(t, nil, "a"))
	must(t, err)
	for i, o := range []ExtractOption{WithFormat(FormatTar), WithCompression(Gzip), WithPassword("x"),
		WithRecovery(), WithFileName("x.tar"), WithZipReaderOptions()} {
		target, _ := sandbox(t)
		if _, err := a.Extract(target, o); !errors.Is(err, fs.ErrInvalid) || fileText(target, "a") != "-" {
			t.Error(i, err)
		}
	}
	target, _ := sandbox(t)
	if _, err := a.Extract(target, WithLimits(Limits{})); err != nil {
		t.Error(err)
	}
	// From a path they are what the archive is opened with.
	path := filepath.Join(t.TempDir(), "a.bin")
	must(t, os.WriteFile(path, storedZip(t, nil, "a"), 0o644))
	target, _ = sandbox(t)
	if _, err := Extract(path, target, WithFormat(FormatZip), WithPassword("x")); err != nil {
		t.Error(err)
	}
}

func TestEmptyPasswordIsRefused(t *testing.T) {
	for _, name := range []string{"a.zip", "a.7z", "a.tar"} {
		dir := t.TempDir()
		if _, err := Create(filepath.Join(dir, name), WithPassword("")); !errors.Is(err, fs.ErrInvalid) {
			t.Error(name, err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Error(name, "left", left)
		}
	}
	if _, err := NewWriter(io.Discard, WithFormat(FormatZip), WithPassword("")); !errors.Is(err, fs.ErrInvalid) {
		t.Error(err)
	}
	if _, err := OpenBytes(storedZip(t, nil, "a"), WithPassword("")); err != nil {
		t.Error(err)
	}
}

// Whatever Create writes, at its highest level, opens with no options.
func TestCreateOutputOpensByDefault(t *testing.T) {
	// Little content is enough: a tar's compressor declares its window before it
	// knows how much is coming. That it did is checked below with a low limit.
	data := make([]byte, 1<<20)

	levels := map[Compression]int{Gzip: 12, BZip2: 9, XZ: 9, Lzip: 9, LZMA: 9, LZ4: 12, Zstd: 22, Brotli: 11}
	// Each container by itself, and each compression around a tar and around one
	// file; the other containers go through the same compressors.
	var names []string
	for _, c := range containers {
		names = append(names, c.write...)
	}
	for _, z := range codecs {
		names = append(names, ".tar"+z.extensions[0], ".bin"+z.extensions[0])
	}
	made := 0
	for i, name := range names {
		path := filepath.Join(t.TempDir(), "n"+strconv.Itoa(i)+name)
		_, ext := splitName(name)
		level := 9
		if z := codecByExtension(ext); z != nil {
			level = levels[z.id]
		}
		w, err := Create(path, WithLevel(level))
		if errors.Is(err, ErrUnsupported) {
			continue
		}
		must(t, err)
		if err := w.Add(&Entry{Name: "f"}, data); errors.Is(err, ErrUnsupported) {
			w.Discard()
			continue
		} else {
			must(t, err)
		}
		must(t, w.Close())
		made++
		a, err := Open(path)
		if err != nil {
			t.Error(name, err)
			continue
		}
		switch name {
		case ".tar.xz", ".tar.lz", ".tar.lzma", ".tar.zst":
			if low, err := Open(path, WithLimits(Limits{MaxWindowSize: 8 << 20})); !errors.Is(err, ErrLimit) {
				t.Error(name, "declares no window over 8 MiB:", err)
				if err == nil {
					low.Close()
				}
			}
		}
		for e, err := range a.Entries() {
			if err != nil {
				t.Error(name, err)
				break
			}
			rc, err := e.Open()
			if err != nil {
				t.Error(name, err)
				break
			}
			got, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || !bytes.Equal(got, data) {
				t.Error(name, len(got), err)
			}
		}
		a.Close()
	}
	if made < 20 {
		t.Error("only made", made)
	}
}
