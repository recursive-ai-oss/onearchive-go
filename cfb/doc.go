// Package cfb reads compound files (OLE structured storage) as described by
// Microsoft's [MS-CFB]: the container of legacy Office documents (.doc, .xls,
// .ppt), Outlook messages (.msg) and installer packages (.msi). Versions 3
// (512-byte sectors) and 4 (4096-byte sectors) are read.
//
// A compound file is a tree of storages, which are like directories, and
// streams, which are like files. Reader.Root returns the root storage, and
// every storage can be listed and searched the same way, so a message stored
// inside another message is read like a file of its own.
//
// The whole structure is checked when the Reader is made: no sector belongs to
// two chains, no chain or directory tree loops, and the limits hold. Stream
// content is read only when asked for. A Reader, its entries and separately
// opened streams may be used from several goroutines at once.
//
// Nothing in this package touches the file system except OpenFile.
package cfb
