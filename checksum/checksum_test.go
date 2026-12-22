package checksum

import (
	"hash/adler32"
	"hash/crc32"
	"hash/crc64"
	"testing"
)

func testData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*i>>3 + i*7)
	}
	return b
}

func TestCombine(t *testing.T) {
	data := testData(3000)
	castagnoli, ecma := crc32.MakeTable(crc32.Castagnoli), crc64.MakeTable(crc64.ECMA)
	for _, cut := range []int{0, 1, 7, 255, 256, 1499, 2999, 3000} {
		a, b := data[:cut], data[cut:]
		n := int64(len(b))
		if got, _ := CombineCRC32(crc32.ChecksumIEEE(a), crc32.ChecksumIEEE(b), n); got != crc32.ChecksumIEEE(data) {
			t.Errorf("CRC-32 cut %d: %08x", cut, got)
		}
		if got, _ := CombineCRC32C(crc32.Checksum(a, castagnoli), crc32.Checksum(b, castagnoli), n); got != crc32.Checksum(data, castagnoli) {
			t.Errorf("CRC-32C cut %d: %08x", cut, got)
		}
		if got, _ := CombineCRC64(crc64.Checksum(a, ecma), crc64.Checksum(b, ecma), n); got != crc64.Checksum(data, ecma) {
			t.Errorf("CRC-64 cut %d: %016x", cut, got)
		}
	}
	for _, n := range []int64{-1, MaxCombineLength + 1} {
		if _, err := CombineCRC32(1, 2, n); err == nil {
			t.Errorf("length %d accepted", n)
		}
	}
	if _, err := CombineCRC64(1, 2, MaxCombineLength); err != nil {
		t.Error(err)
	}
}

func TestUpdateAdler32(t *testing.T) {
	data := testData(20000)
	for i := range data[:12000] {
		data[i] = 0xff
	}
	for _, cut := range []int{0, 1, 5552, 5553, 11104, 20000} {
		if got, want := UpdateAdler32(adler32.Checksum(data[:cut]), data[cut:]), adler32.Checksum(data); got != want {
			t.Errorf("cut %d: %08x, want %08x", cut, got, want)
		}
	}
}

func TestDigestsMatchOneShot(t *testing.T) {
	data := testData(200)
	h32, h64 := NewXXH32(5), NewXXH64(5)
	for n := range len(data) {
		h32.Reset()
		h64.Reset()
		h32.Write(data[:n/3])
		h32.Write(data[n/3 : n])
		h64.Write(data[:n/3])
		h64.Write(data[n/3 : n])
		if h32.Sum32() != XXH32(data[:n], 5) || h64.Sum64() != XXH64(data[:n], 5) {
			t.Fatalf("length %d differs", n)
		}
	}
	if got := NewXXH32(0).Sum(nil); string(got) != "\x02\xcc\x5d\x05" {
		t.Errorf("Sum: %x", got)
	}
}
