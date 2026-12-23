// Package gzip reads and writes gzip files (RFC 1952): one or more members, each
// a header, Deflate data, a CRC-32 and the length.
//
// A reader accepts zero bytes from the end of the last member to the end of the
// input, the padding that tape and block devices leave, as the gzip command
// does. Other trailing data is an error unless WithTrailingData is given.
package gzip
