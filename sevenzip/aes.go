package sevenzip

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"sync"
	"unicode/utf16"

	"recursiveai.org/go/onearchive/internal/core"
)

// 7zAES: AES-256 in CBC mode over the whole stream, the last block padded. The
// coder's properties hold the key-derivation power, a salt and the IV; the key
// is SHA-256 over 2^power repetitions of salt, the password in UTF-16LE and a
// 64-bit little-endian round counter.

type aesProps struct {
	power    int
	salt, iv []byte
}

// parseAESProps reads the coder properties: byte 0 holds the power in its low
// six bits and in bits 7 and 6 the low bit of the salt and IV sizes, byte 1 the
// rest of both sizes, then the salt and the IV.
func parseAESProps(b []byte) (p aesProps, ok bool) {
	if len(b) < 2 {
		return p, false
	}
	salt := int(b[0]>>7) + int(b[1]>>4)
	iv := int(b[0]>>6&1) + int(b[1]&15)
	if len(b) != 2+salt+iv || iv != aes.BlockSize {
		return p, false
	}
	p.power = int(b[0] & 0x3F)
	p.salt, p.iv = b[2:2+salt], b[2+salt:]
	return p, true
}

func utf16le(s string) []byte {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return out
}

const roundsPerBatch = 64

// deriveKey does the 2^power rounds, watching ctx.
func deriveKey(ctx context.Context, password, salt []byte, power int) ([]byte, error) {
	unit := len(salt) + len(password) + 8
	batch := make([]byte, 0, unit*roundsPerBatch)
	for range roundsPerBatch {
		batch = append(append(batch, salt...), password...)
		batch = append(batch, make([]byte, 8)...)
	}
	h := sha256.New()
	rounds := uint64(1) << power
	for i := uint64(0); i < rounds; {
		n := min(rounds-i, roundsPerBatch)
		for k := range n {
			binary.LittleEndian.PutUint64(batch[int(k+1)*unit-8:], i+k)
		}
		h.Write(batch[:int(n)*unit])
		i += n
		if i&(1<<16-1) == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	return h.Sum(nil), nil
}

type cachedKey struct {
	key  []byte
	used uint64 // keyCache.uses at the latest use
}

// put caches a key, in place of the least recently used one if there is no room.
func (c *keyCache) put(id string, key []byte) {
	if c.keys == nil {
		c.keys = make(map[string]*cachedKey)
	}
	if len(c.keys) >= maxCachedKeys {
		oldest, at := "", uint64(math.MaxUint64)
		for other, k := range c.keys {
			if k.used < at {
				oldest, at = other, k.used
			}
		}
		delete(c.keys, oldest)
	}
	c.uses++
	c.keys[id] = &cachedKey{key, c.uses}
}

// keyCache holds the keys a Reader has derived and counts the work spent.
type keyCache struct {
	mu    sync.Mutex
	keys  map[string]*cachedKey
	uses  uint64 // orders the uses of the cached keys
	spent uint64 // rounds
}

const (
	maxCachedKeys  = 64
	keyBudget      = 16 // times the most one key may cost
	maxPower       = 62
	derivationCost = 64 // rounds charged on top of each derivation
)

func (r *Reader) key(ctx context.Context, p aesProps) ([]byte, error) {
	limit := r.cfg.maxPower
	if limit == 0 {
		limit = DefaultMaxKeyDerivationPower
	}
	if limit < 0 || limit > maxPower {
		limit = maxPower
	}
	if p.power > limit {
		return nil, &LimitError{Format: formatName, Limit: "MaxKeyDerivationPower", Max: int64(limit), Value: int64(p.power)}
	}
	id := string(append([]byte{byte(p.power)}, p.salt...))
	c := &r.keys
	c.mu.Lock()
	defer c.mu.Unlock()
	if k := c.keys[id]; k != nil {
		c.uses++
		k.used = c.uses
		return k.key, nil
	}
	budget := ^uint64(0)
	if limit < 58 {
		budget = keyBudget<<limit + 1<<16
	}
	cost := uint64(1)<<p.power + derivationCost
	if cost > budget-c.spent {
		return nil, &LimitError{Format: formatName, Limit: "MaxKeyDerivationPower", Max: int64(limit), Value: int64(p.power)}
	}
	k, err := deriveKey(ctx, utf16le(r.cfg.password), p.salt, p.power)
	if err != nil {
		return nil, err
	}
	c.spent += cost
	c.put(id, k)
	return k, nil
}

// decrypter turns a stream of whole AES blocks back into plain text.
type decrypter struct {
	src   io.Reader
	mode  cipher.BlockMode
	buf   []byte
	plain []byte // decrypted and not yet returned
	err   error
}

func newDecrypter(src io.Reader, key, iv []byte) (*decrypter, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &decrypter{src: src, mode: cipher.NewCBCDecrypter(block, iv), buf: make([]byte, 1<<14)}, nil
}

func (d *decrypter) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		n, err := io.ReadFull(d.src, d.buf)
		if err == io.ErrUnexpectedEOF {
			err = io.EOF
		}
		d.err = err
		if n%aes.BlockSize != 0 {
			d.err = &core.FormatError{Format: formatName, Offset: -1, Expected: "encrypted data in whole blocks of 16 bytes"}
			n -= n % aes.BlockSize
		}
		d.mode.CryptBlocks(d.buf[:n], d.buf[:n])
		d.plain = d.buf[:n]
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}

// encrypter encrypts what is written to it; finish pads the last block with
// zeros.
type encrypter struct {
	w    io.Writer
	mode cipher.BlockMode
	buf  []byte
}

func newEncrypter(w io.Writer, key, iv []byte) (*encrypter, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &encrypter{w: w, mode: cipher.NewCBCEncrypter(block, iv), buf: make([]byte, 0, 1<<14)}, nil
}

func (e *encrypter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(len(p), cap(e.buf)-len(e.buf))
		e.buf = append(e.buf, p[:k]...)
		p = p[k:]
		if len(e.buf) == cap(e.buf) {
			if err := e.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (e *encrypter) flush() error {
	e.mode.CryptBlocks(e.buf, e.buf)
	_, err := e.w.Write(e.buf)
	e.buf = e.buf[:0]
	return err
}

func (e *encrypter) finish() error {
	var zeros [aes.BlockSize]byte
	if r := len(e.buf) % aes.BlockSize; r != 0 {
		e.buf = append(e.buf, zeros[r:]...)
	}
	return e.flush()
}
