// Package flate reads and writes raw Deflate data (RFC 1951), without a zlib or
// gzip wrapper. Input is treated as hostile: output is bounded by the limits and
// every malformation is a typed error.
package flate
