// Package zip reads and writes ZIP archives as described by PKWARE's APPNOTE,
// with ZIP64, streaming writes, raw entry copy and opt-in recovery of damaged
// files.
//
// Names are reported as stored. Nothing in this package touches the file system
// except OpenFile.
package zip
