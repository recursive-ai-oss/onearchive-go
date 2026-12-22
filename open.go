package onearchive

import (
	"os"
	"path/filepath"
)

// Open opens the archive in the named file; Close releases it. A path that is
// not a regular file, such as a pipe, is read as by NewStreamReader.
func Open(path string, opts ...Option) (*Archive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	var a *Archive
	if err == nil {
		opts = append([]Option{WithFileName(filepath.Base(path))}, opts...)
		if info.Mode().IsRegular() {
			a, err = NewReader(f, info.Size(), opts...)
		} else {
			a, err = NewStreamReader(f, opts...)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	a.closer = f
	return a, nil
}
