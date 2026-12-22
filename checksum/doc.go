// Package checksum holds the checksums that onearchive's formats use and the
// standard library lacks: the xxHash digests XXH32 and XXH64, combining the
// CRCs of two pieces of data, and continuing an Adler-32.
//
// For the CRCs and Adler-32 themselves use the standard library:
//
//	CRC-32 (gzip, zip)   crc32.ChecksumIEEE, crc32.NewIEEE
//	CRC-32C              crc32.New(crc32.MakeTable(crc32.Castagnoli))
//	CRC-64 (xz)          crc64.New(crc64.MakeTable(crc64.ECMA))
//	Adler-32 (zlib)      adler32.Checksum, adler32.New
//
// Every function here gives the same result on every platform.
package checksum
