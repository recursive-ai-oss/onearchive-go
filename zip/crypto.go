package zip

// Encrypted entry data: WinZip AES (the WinZip "AES Encryption Information"
// specification, AE-1 and AE-2) and traditional PKWARE encryption (APPNOTE 6.1).

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"io"
)

const (
	aesIterations  = 1000
	aesVerifierLen = 2
	aesCodeLen     = 10
	cryptoHeadLen  = 12 // traditional encryption
	authentication = "authentication code"
)

// aesField is the content of the extra field 0x9901.
type aesField struct {
	version  uint8 // 1 for AE-1, 2 for AE-2
	strength uint8 // 1, 2, 3 for 128, 192 and 256-bit keys
	method   Method
}

func (f aesField) keyLen() int  { return 8 + 8*int(f.strength) }
func (f aesField) saltLen() int { return f.keyLen() / 2 }

// overhead is what AES adds to the compressed data.
func (f aesField) overhead() int64 { return int64(f.saltLen()) + aesVerifierLen + aesCodeLen }

// appendRecord appends the extra field record.
func (f aesField) appendRecord(b []byte) []byte {
	le := binary.LittleEndian
	b = le.AppendUint16(le.AppendUint16(b, extraAES), 7)
	b = append(le.AppendUint16(b, uint16(f.version)), 'A', 'E', f.strength)
	return le.AppendUint16(b, uint16(f.method))
}

const aesRecordLen = 11

// keys derives the cipher, the authentication hash and the password verifier.
func (f aesField) keys(password string, salt []byte) (cipher.Block, hash.Hash, []byte, error) {
	n := f.keyLen()
	k, err := pbkdf2.Key(sha1.New, password, salt, aesIterations, 2*n+aesVerifierLen)
	if err != nil {
		return nil, nil, nil, err
	}
	block, err := aes.NewCipher(k[:n])
	if err != nil {
		return nil, nil, nil, err
	}
	return block, hmac.New(sha1.New, k[n:2*n]), k[2*n:], nil
}

// ctrLE is AES in counter mode with a little-endian counter that starts at 1,
// which crypto/cipher does not have.
type ctrLE struct {
	block   cipher.Block
	counter uint64
	stream  [aes.BlockSize]byte
	used    int // bytes of stream used up
}

func newCTR(block cipher.Block) *ctrLE { return &ctrLE{block: block, used: aes.BlockSize} }

func (c *ctrLE) next() {
	c.counter++
	var in [aes.BlockSize]byte
	binary.LittleEndian.PutUint64(in[:], c.counter)
	c.block.Encrypt(c.stream[:], in[:])
	c.used = 0
}

func (c *ctrLE) XORKeyStream(dst, src []byte) {
	for len(src) > 0 {
		if c.used == aes.BlockSize {
			c.next()
		}
		n := subtle.XORBytes(dst, src, c.stream[c.used:])
		c.used += n
		dst, src = dst[n:], src[n:]
	}
}

// zipCrypto is the state of traditional encryption: three keys (APPNOTE 6.1.5).
type zipCrypto struct{ k0, k1, k2 uint32 }

func newZipCrypto(password string) zipCrypto {
	z := zipCrypto{0x12345678, 0x23456789, 0x34567890}
	for i := range len(password) {
		z.update(password[i])
	}
	return z
}

func (z *zipCrypto) update(c byte) {
	z.k0 = crc32.IEEETable[byte(z.k0)^c] ^ z.k0>>8
	z.k1 = (z.k1+z.k0&0xff)*134775813 + 1
	z.k2 = crc32.IEEETable[byte(z.k2)^byte(z.k1>>24)] ^ z.k2>>8
}

func (z *zipCrypto) decrypt(p []byte) {
	for i, c := range p {
		t := z.k2&0xffff | 2
		c ^= byte(t * (t ^ 1) >> 8)
		z.update(c)
		p[i] = c
	}
}

// decrypter turns an entry's stored bytes into its compressed data.
type decrypter struct {
	name string
	off  int64     // of the local header
	raw  io.Reader // the stored bytes
	left int64     // encrypted bytes not yet read

	ctr *ctrLE // AES
	mac hash.Hash
	zc  zipCrypto

	checked bool
	err     error // of the check
}

// cryptoInfo is what decrypting an entry takes.
type cryptoInfo struct {
	aes     aesField // zero strength for traditional encryption
	flags   uint16
	crc     uint32
	dosTime uint16
}

func (c cryptoInfo) overhead() int64 {
	if c.aes.strength != 0 {
		return c.aes.overhead()
	}
	return cryptoHeadLen
}

// openDecrypter reads what precedes the encrypted data in raw, which holds
// csize bytes, and checks the password against it.
func openDecrypter(raw io.Reader, k cryptoInfo, csize int64, password, name string, off int64) (*decrypter, error) {
	if password == "" {
		return nil, &PasswordError{Format: format, Entry: name}
	}
	d := &decrypter{name: name, off: off, raw: raw, left: csize - k.overhead()}
	if d.left < 0 {
		return nil, formatError(name, off, "room for the encryption header")
	}
	wrong := &PasswordError{Format: format, Entry: name, Wrong: true}
	if k.aes.strength == 0 {
		var head [cryptoHeadLen]byte
		if err := d.read(head[:], "an encryption header"); err != nil {
			return nil, err
		}
		d.zc = newZipCrypto(password)
		d.zc.decrypt(head[:])
		// The last byte is that of the CRC-32 (APPNOTE 6.1.6). With a data
		// descriptor the CRC-32 is not known when the header is made, and
		// writers use the time instead.
		check := head[cryptoHeadLen-1]
		if check != byte(k.crc>>24) && (k.flags&FlagDataDescriptor == 0 || check != byte(k.dosTime>>8)) {
			return nil, wrong
		}
		return d, nil
	}
	n := k.aes.saltLen()
	head := make([]byte, n+aesVerifierLen)
	if err := d.read(head, "a salt and password verifier"); err != nil {
		return nil, err
	}
	block, mac, verifier, err := k.aes.keys(password, head[:n])
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(verifier, head[n:]) != 1 {
		return nil, wrong
	}
	d.ctr, d.mac = newCTR(block), mac
	return d, nil
}

func (d *decrypter) read(p []byte, expected string) error {
	_, err := io.ReadFull(d.raw, p)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &FormatError{Format: format, Entry: d.name, Offset: d.off, Expected: expected, Err: io.ErrUnexpectedEOF}
	}
	return err
}

func (d *decrypter) Read(p []byte) (int, error) {
	if d.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > d.left {
		p = p[:d.left]
	}
	n, err := d.raw.Read(p)
	d.left -= int64(n)
	if d.mac != nil {
		d.mac.Write(p[:n])
		d.ctr.XORKeyStream(p[:n], p[:n])
	} else {
		d.zc.decrypt(p[:n])
	}
	if err == io.EOF {
		err = nil
		if d.left > 0 {
			err = &FormatError{Format: format, Entry: d.name, Offset: d.off, Expected: "entry data", Err: io.ErrUnexpectedEOF}
		}
	}
	return n, err
}

// verify passes over what a decoder left unread and checks the authentication
// code, which traditional encryption does not have.
func (d *decrypter) verify() error {
	if d.mac == nil || d.checked {
		return d.err
	}
	d.checked = true
	var buf [4096]byte
	for d.left > 0 {
		if _, err := d.Read(buf[:]); err != nil {
			d.err = err
			return err
		}
	}
	var code [aesCodeLen]byte
	if d.err = d.read(code[:], "an authentication code"); d.err == nil && !hmac.Equal(d.mac.Sum(nil)[:aesCodeLen], code[:]) {
		d.err = &ChecksumError{Format: format, Entry: d.name, Offset: d.off, Checksum: authentication}
	}
	return d.err
}

// encrypter encrypts one entry's compressed data with AES.
type encrypter struct {
	ctr *ctrLE
	mac hash.Hash
	buf []byte
}

// start draws a salt from random, or crypto/rand, and returns it followed by
// the password verifier: what goes before the data.
func (e *encrypter) start(f aesField, password string, random io.Reader) ([]byte, error) {
	if random == nil {
		random = rand.Reader
	}
	n := f.saltLen()
	head := make([]byte, n, n+aesVerifierLen)
	if _, err := io.ReadFull(random, head); err != nil {
		return nil, errors.Join(errors.New("zip: no salt from the random source"), err)
	}
	block, mac, verifier, err := f.keys(password, head)
	if err != nil {
		return nil, err
	}
	e.ctr, e.mac = newCTR(block), mac
	return append(head, verifier...), nil
}

// seal appends p, encrypted, to dst.
func (e *encrypter) seal(dst, p []byte) []byte {
	at := len(dst)
	dst = append(dst, p...)
	e.ctr.XORKeyStream(dst[at:], dst[at:])
	e.mac.Write(dst[at:])
	return dst
}

// code is the authentication code, which follows the data.
func (e *encrypter) code() []byte { return e.mac.Sum(nil)[:aesCodeLen] }
