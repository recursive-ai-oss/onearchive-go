// Package lzmadec decodes LZMA and LZMA2 data. The lzma, xz and lzip packages
// are built on it.
package lzmadec

import "io"

const minInputBuffer = 32 << 10

// Input is a buffered view of compressed data that never loses track of how
// much has been used. A container shares one Input with the Decoder, so that
// what follows the compressed data is still there to be read.
type Input struct {
	r     io.Reader
	store []byte // owned read buffer
	buf   []byte // unused data is buf[rp:]
	rp    int
	base  int64 // input offset of buf[0]
	err   error // why no more data will come; io.EOF at a clean end
}

// Reset starts over on r.
func (in *Input) Reset(r io.Reader) {
	if in.store == nil {
		in.store = make([]byte, minInputBuffer)
	}
	in.r, in.buf, in.rp, in.base, in.err = r, in.store[:0], 0, 0, nil
}

// ResetBytes starts over on a slice, which is used in place.
func (in *Input) ResetBytes(b []byte) {
	in.r, in.buf, in.rp, in.base, in.err = nil, b, 0, 0, io.EOF
}

// Release drops the references to the caller's data.
func (in *Input) Release() {
	in.r, in.buf, in.rp, in.err = nil, nil, 0, nil
}

// Fill reads until at least n unused bytes are buffered or no more will come.
// It reports whether there are n.
func (in *Input) Fill(n int) bool {
	for empty := 0; len(in.buf)-in.rp < n && in.err == nil; {
		if cap(in.store) < n {
			s := make([]byte, max(n, 2*cap(in.store)))
			in.buf = s[:copy(s, in.buf[in.rp:])]
			in.store = s[:cap(s)]
			in.base += int64(in.rp)
			in.rp = 0
		} else if in.rp > 0 && cap(in.store)-in.rp < n || in.rp == len(in.buf) {
			in.base += int64(in.rp)
			in.buf = in.store[:copy(in.store[:cap(in.store)], in.buf[in.rp:])]
			in.rp = 0
		}
		m, err := in.r.Read(in.buf[len(in.buf):cap(in.buf)])
		in.buf = in.buf[:len(in.buf)+m]
		if err != nil {
			in.err = err
		} else if m == 0 {
			if empty++; empty == 100 {
				in.err = io.ErrNoProgress
			}
		} else {
			empty = 0
		}
	}
	return len(in.buf)-in.rp >= n
}

// Bytes returns the buffered unused data, valid until the next Fill or Reset.
func (in *Input) Bytes() []byte { return in.buf[in.rp:] }

// Advance marks n bytes of Bytes as used.
func (in *Input) Advance(n int) { in.rp += n }

// Offset is the number of bytes used since Reset.
func (in *Input) Offset() int64 { return in.base + int64(in.rp) }

// Ended reports whether no data will be added to what is buffered.
func (in *Input) Ended() bool { return in.err != nil }

// Err returns the error of the underlying reader, if it failed rather than
// ended.
func (in *Input) Err() error {
	if in.err == io.EOF {
		return nil
	}
	return in.err
}
