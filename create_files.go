package onearchive

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/ar"
	"recursiveai.org/go/onearchive/iso9660"
)

// Create makes an archive or compressed file at path, replacing what is there.
// The name gives the format and compression where WithFormat and
// WithCompression do not: .tar, .zip, .7z, .cpio, .a, .ar, .iso and .cfb, with
// .gz, .bz2, .xz, .lz, .lz4, .zst, .br or .lzma (and .tgz, .tbz2, .txz, .tlz,
// .tlz4, .tzst) around any of them but a compound file, and one of those alone
// around a single file.
//
// The output is written beside path under a temporary name and takes its place
// only when Close succeeds. After an error, a cancellation or Discard, path is
// as it was and nothing is left behind.
//
//	w, err := onearchive.Create("backup.tar.gz")
//	if err != nil {
//		return err
//	}
//	defer w.Discard()
//	if err := w.AddPath("photos", ""); err != nil {
//		return err
//	}
//	return w.Close()
func Create(path string, opts ...CreateOption) (*Writer, error) {
	w := &Writer{}
	for _, o := range opts {
		o.applyCreate(&w.cfg)
	}
	format, comp, err := choose(&w.cfg, path)
	if err != nil {
		return nil, err
	}
	w.format = format
	// Refuse what cannot be written before touching the file system.
	w.out = io.Discard
	if err := w.start(comp); err != nil {
		return nil, err
	}
	f, err := createBeside(path)
	if err != nil {
		return nil, err
	}
	// An image and an ar archive are assembled when closed: their content
	// waits in a file beside the output, not in memory. A spool given in the
	// options comes after this one and replaces it.
	if format == FormatISO || format == FormatAr {
		if f.spool, err = createTemp(path); err != nil {
			f.remove()
			return nil, err
		}
		if format == FormatISO {
			w.cfg.iso = append(isoWriterOptions{iso9660.WithSpool(f.spool)}, w.cfg.iso...)
		} else {
			w.cfg.ar = append(arWriterOptions{ar.WithSpool(f.spool)}, w.cfg.ar...)
		}
		if info, err := f.spool.Stat(); err == nil {
			w.skip = append(w.skip, info)
		}
	}
	w.file, w.out, w.z, w.cw = f, f, nil, nil
	if err := w.start(comp); err != nil {
		f.remove()
		return nil, err
	}
	if info, err := f.f.Stat(); err == nil {
		w.skip = append(w.skip, info)
	}
	if info, err := os.Stat(path); err == nil {
		w.skip = append(w.skip, info)
	}
	return w, nil
}

// atomicFile is a file that is written under a temporary name and renamed into
// place when complete.
type atomicFile struct {
	f     *os.File
	spool *os.File // nil without one
	buf   *bufio.Writer
	path  string
	done  bool
}

func createBeside(path string) (*atomicFile, error) {
	f, err := createTemp(path)
	if err != nil {
		return nil, err
	}
	return &atomicFile{f: f, buf: bufio.NewWriterSize(f, 1<<16), path: path}, nil
}

// createTemp makes a new file beside path.
func createTemp(path string) (*os.File, error) {
	dir, base := filepath.Split(path)
	// The name has no part in the output, so a random one does no harm.
	base = base[:min(len(base), 100)]
	for try := 0; ; try++ {
		name := dir + "." + base + "." + strconv.FormatUint(rand.Uint64(), 36) + ".tmp"
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil || !errors.Is(err, fs.ErrExist) || try == 100 {
			return f, err
		}
	}
}

// dropSpool removes the spool file, if there is one.
func (a *atomicFile) dropSpool() {
	if a.spool != nil {
		a.spool.Close()
		os.Remove(a.spool.Name())
		a.spool = nil
	}
}

// Write and Seek let a format that patches its start, as 7z does, write the
// file without holding it in memory.
func (a *atomicFile) Write(p []byte) (int, error) { return a.buf.Write(p) }

// Seek implements io.Seeker.
func (a *atomicFile) Seek(offset int64, whence int) (int64, error) {
	if err := a.buf.Flush(); err != nil {
		return 0, err
	}
	return a.f.Seek(offset, whence)
}

func (a *atomicFile) commit() error {
	a.dropSpool()
	if err := a.buf.Flush(); err != nil {
		return err
	}
	if err := a.f.Close(); err != nil {
		return err
	}
	if err := os.Rename(a.f.Name(), a.path); err != nil {
		return err
	}
	a.done = true
	return nil
}

func (a *atomicFile) remove() error {
	if a.done {
		return nil
	}
	a.done = true
	a.dropSpool()
	a.f.Close() // it may be closed already
	return os.Remove(a.f.Name())
}

// AddPath adds the file or directory tree at path under name, with '/' between
// components. An empty name stands for the last element of path; "." puts the
// contents of a directory at the root of the archive, as does an empty name for
// a path such as "." or "/" that has no last element.
//
// A directory is added before what it holds, in the byte order of the names.
// Permissions and modification times, to the second, come from the files;
// owners are not recorded. Symbolic links are stored as links unless
// WithFollowSymlinks. Devices, sockets and pipes are refused. The output itself
// is left out if it is in the tree. Files are read by this call, or by Close
// with WithNormalized.
func (w *Writer) AddPath(path, name string) error {
	return w.AddPathContext(context.Background(), path, name)
}

// AddPathContext is AddPath, failing with ctx's error once ctx is done.
func (w *Writer) AddPathContext(ctx context.Context, path, name string) error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return errWriterClosed
	}
	if name == "" {
		name = filepath.Base(path)
		if name == ".." || name == string(filepath.Separator) || name == filepath.VolumeName(path) {
			name = "."
		}
	}
	if name != "." {
		name = strings.TrimRight(filepath.ToSlash(name), "/")
	}
	err := w.addTree(ctx, diskTree{}, path, name)
	if err != nil {
		return w.fail(err)
	}
	return nil
}

// AddFS adds everything in fsys at the root of the archive, as AddPath adds a
// directory's contents. A symbolic link needs a file system that can read links
// (a ReadLink method) or WithFollowSymlinks.
func (w *Writer) AddFS(fsys fs.FS) error { return w.AddFSContext(context.Background(), fsys) }

// AddFSContext is AddFS, failing with ctx's error once ctx is done.
func (w *Writer) AddFSContext(ctx context.Context, fsys fs.FS) error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return errWriterClosed
	}
	err := w.addTree(ctx, fsTree{fsys}, ".", ".")
	if err != nil {
		return w.fail(err)
	}
	return nil
}

// tree is what files are added from: the disk or an fs.FS.
type tree interface {
	lstat(p string) (fs.FileInfo, error)
	stat(p string) (fs.FileInfo, error)
	readLink(p string) (string, error)
	readDir(p string) ([]fs.DirEntry, error)
	join(dir, name string) string
	open(p string) (io.ReadCloser, error)
}

type diskTree struct{}

func (diskTree) lstat(p string) (fs.FileInfo, error)     { return os.Lstat(p) }
func (diskTree) stat(p string) (fs.FileInfo, error)      { return os.Stat(p) }
func (diskTree) readDir(p string) ([]fs.DirEntry, error) { return os.ReadDir(p) }
func (diskTree) join(dir, name string) string            { return filepath.Join(dir, name) }
func (diskTree) open(p string) (io.ReadCloser, error)    { return os.Open(p) }

func (diskTree) readLink(p string) (string, error) {
	t, err := os.Readlink(p)
	return filepath.ToSlash(t), err
}

type fsTree struct{ fsys fs.FS }

func (t fsTree) stat(p string) (fs.FileInfo, error)      { return fs.Stat(t.fsys, p) }
func (t fsTree) readDir(p string) ([]fs.DirEntry, error) { return fs.ReadDir(t.fsys, p) }
func (t fsTree) join(dir, name string) string            { return path.Join(dir, name) }
func (t fsTree) open(p string) (io.ReadCloser, error)    { return t.fsys.Open(p) }

// lstat is asked only for the root; what is below comes from its directory,
// which does not follow links.
func (t fsTree) lstat(p string) (fs.FileInfo, error) { return t.stat(p) }

func (t fsTree) readLink(p string) (string, error) {
	if l, ok := t.fsys.(interface{ ReadLink(string) (string, error) }); ok {
		return l.ReadLink(p)
	}
	return "", &UnsupportedError{Format: "onearchive", Entry: p, Feature: "a symbolic link in a file system without ReadLink"}
}

// maxTreeDepth ends a walk through links whose cycle cannot be seen, in a file
// system that does not identify its files.
const maxTreeDepth = 1000

// addTree adds p and what is under it as name.
func (w *Writer) addTree(ctx context.Context, t tree, p, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := t.lstat(p)
	if err != nil {
		return err
	}
	return w.addInfo(ctx, t, p, name, info, nil)
}

// addInfo is addTree with what is known of p; above holds the directories it
// is in.
func (w *Writer) addInfo(ctx context.Context, t tree, p, name string, info fs.FileInfo, above []fs.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 && w.cfg.follow {
		var err error
		if info, err = t.stat(p); err != nil {
			return err
		}
	}
	for _, own := range w.skip {
		if os.SameFile(own, info) {
			return nil
		}
	}
	mode := info.Mode()
	e := Entry{Name: name, Mode: mode, HasMode: true, Modified: info.ModTime().Truncate(time.Second)}
	switch {
	case mode.IsDir():
		for _, a := range above {
			if os.SameFile(a, info) {
				return &fs.PathError{Op: "add", Path: p, Err: errors.New("symbolic link cycle")}
			}
		}
		if len(above) == maxTreeDepth {
			return &LimitError{Format: "onearchive", Entry: name, Limit: "MaxNameDepth", Max: maxTreeDepth, Value: maxTreeDepth + 1}
		}
		if name != "." {
			e.Type = TypeDir
			if err := w.put(ctx, e, source{}); err != nil {
				return err
			}
		}
		list, err := t.readDir(p)
		if err != nil {
			return err
		}
		above = append(above, info)
		for _, d := range list {
			child, err := d.Info()
			if err != nil {
				return err
			}
			childName := d.Name()
			if name != "." {
				childName = name + "/" + childName
			}
			if err := w.addInfo(ctx, t, t.join(p, d.Name()), childName, child, above); err != nil {
				return err
			}
		}
		return nil
	case name == ".":
		return &fs.PathError{Op: "add", Path: p, Err: errors.New("not a directory, so it needs a name")}
	case mode&fs.ModeSymlink != 0:
		target, err := t.readLink(p)
		if err != nil {
			return err
		}
		e.Type, e.Linkname = TypeSymlink, target
		return w.put(ctx, e, source{})
	case mode.IsRegular():
		return w.put(ctx, e, source{open: func() (io.ReadCloser, error) { return t.open(p) }, size: info.Size()})
	}
	return &UnsupportedError{Format: "onearchive", Entry: name, Feature: "adding a device, socket or pipe"}
}
