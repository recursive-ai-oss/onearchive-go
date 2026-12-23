package lzma_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"recursiveai.org/go/onearchive/lzma"
)

// The streams below were built chunk by chunk with this module's encoder. xz
// 5.8.3 and 7-Zip 26.05 decode the accepted ones to the text given and refuse
// the others. Names list the chunks' control bytes: u1 and u2 are stored
// chunks, with and without a dictionary reset.

var chunkOrders = []struct {
	name   string
	packed string
	want   string // "" for a stream that must be refused
}{
	{"e0 u2 80", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46002000f67616d6d61206b6170706120" +
		"696f746180003f001600ac844d6faf4901a7390285e528c675cde01e9b32076000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"e0 u2 80 u2 80", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46002000f67616d6d61206b6170706120" +
		"696f746180003f001600ac844d6faf4901a7390285e528c675cde01e9b32076002000b696f746120616c706861207a80003f000600b7990897744000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta thetaiota alpha zepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"e0 u2 u2 80", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46002000f67616d6d61206b6170706120" +
		"696f746102003f657073696c6f6e2062657461207a65746120746865746120657461207a6574612065746120696f746120696f74612074686574612074686574" +
		"6120746865746180000b0009009aadea181aa9c4c90000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta thetaiota alpha z"},
	{"e0 u2 a0", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46002000f67616d6d61206b6170706120" +
		"696f7461a0003f001600a04c364631a4cacfe31c571d6ac912e5d7616c4d7c0000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"e0 u2 c0", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46002000f67616d6d61206b6170706120" +
		"696f7461c0003f00165d00a04c364631a4cacfe31c571d6ac912e5d7616c4d7c0000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"e0 u1 c0", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46001000f67616d6d61206b6170706120" +
		"696f7461c0003f00235d00329ccc1c676c44c7f4edba216245977539b8d9444cc90f17848a76a4aa0439d39bd9fb00",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"u1 c0", "01003f62657461207468657461207468657461206b61707061206265746120696f7461207a65746120616c7068612065746120616c70686120657073696c6f6e" +
		"206265c0000f000b5d0033988e856fe6d0b43cd38000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iota"},
	{"u1 u2 c0", "01003f62657461207468657461207468657461206b61707061206265746120696f7461207a65746120616c7068612065746120616c70686120657073696c6f6e" +
		"20626502000f67616d6d61206b6170706120696f7461c0003f00165d00a04c364631a4cacfe31c571d6ac912e5d7616c4d7c0000",
		"beta theta theta kappa beta iota zeta alpha eta alpha epsilon begamma kappa iotaepsilon beta zeta theta eta zeta eta iota iota theta theta theta"},
	{"e0 u1 80", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46001000f67616d6d61206b6170706120" +
		"696f746180003f001f003eee67f1adafae23ddf3bf8033652faca5f32957c8c1b15880f5fa44cbcfc000",
		""},
	{"e0 u1 a0", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46001000f67616d6d61206b6170706120" +
		"696f7461a0003f002300329ccc1c676c44c7f4edba216245977539b8d9444cc90f17848a76a4aa0439d39bd9fb00",
		""},
	{"e0 u1 u2 80", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46001000f67616d6d61206b6170706120" +
		"696f746102003f657073696c6f6e2062657461207a65746120746865746120657461207a6574612065746120696f746120696f74612074686574612074686574" +
		"6120746865746180000b000b009aad10ebcc3eb12258f5a000",
		""},
	{"e0 u1 u2 a0", "e0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46001000f67616d6d61206b6170706120" +
		"696f746102003f657073696c6f6e2062657461207a65746120746865746120657461207a6574612065746120696f746120696f74612074686574612074686574" +
		"61207468657461a0000b000c008c8a5d361ccdefb480e5b00000",
		""},
	{"u1 80", "01003f62657461207468657461207468657461206b61707061206265746120696f7461207a65746120616c7068612065746120616c70686120657073696c6f6e" +
		"20626580000f000b0033988e856fe6d0b43cd38000",
		""},
	{"u2 c0", "02003f62657461207468657461207468657461206b61707061206265746120696f7461207a65746120616c7068612065746120616c70686120657073696c6f6e" +
		"206265c0000f000b5d0033988e856fe6d0b43cd38000",
		""},
	{"80", "80003f002a0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46000",
		""},
	{"c0", "c0003f002a5d0031194aee94af4bd70b81fa3f190142c6d480c3b712755b60996ac81c2700c543347badb13def27c5d46000",
		""},
}

// ulikunitzStored was written by github.com/ulikunitz/xz v0.5.18, an LZMA2
// Writer2 with a 4 KiB dictionary that was flushed after each of: text, 64 bytes
// that do not compress, text, those bytes again, text. Its chunks are e0, 02,
// 80, 80, 80. xz 5.8.3 decodes it to the same bytes.
const ulikunitzStored = "e000b300325d003a1a08ce76c7e5e9d60734c3d10ebfce55e1aabde0e48f9801dd8de507549e65255f273a6a7eb4d34903a1a5d5637dd1d80002003f3c5e81b4" +
	"0c5ec68e04a3406c97d63cfbdc53ae88371a125121b5956143c0ee2d55fb638c77fee0b6f5f9275faf297e2c97df5404f33bd406620b5821cf68259c8000b300" +
	"0600ba51cfb08c0080003f000500dcc0ce20008000b3000500de7c9a000000"

func ulikunitzPlain() []byte {
	text := []byte(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 4))
	noise := make([]byte, 64)
	x := uint32(1)
	for i := range noise {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	return bytes.Join([][]byte{text, noise, text, noise, text}, nil)
}

func TestLZMA2ChunkOrders(t *testing.T) {
	check := func(name, packed string, want []byte) {
		data, err := hex.DecodeString(packed)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := lzma.DecompressLZMA2(nil, data, 8)
		z, err2 := lzma.NewLZMA2Reader(iotest.OneByteReader(bytes.NewReader(data)), 8)
		if err2 != nil {
			t.Fatal(err2)
		}
		pieces, err2 := io.ReadAll(z)
		for how, r := range map[string]struct {
			got []byte
			err error
		}{"one call": {whole, err}, "stream": {pieces, err2}} {
			switch {
			case want == nil:
				if !errors.Is(r.err, lzma.ErrFormat) {
					t.Errorf("%s, %s: %v, want ErrFormat", name, how, r.err)
				}
			case r.err != nil || !bytes.Equal(r.got, want):
				t.Errorf("%s, %s: %q, %v", name, how, r.got, r.err)
			}
		}
	}
	for _, c := range chunkOrders {
		var want []byte
		if c.want != "" {
			want = []byte(c.want)
		}
		check(c.name, c.packed, want)
	}
	check("ulikunitz", ulikunitzStored, ulikunitzPlain())
}
