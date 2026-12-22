// Package cfb reads and writes compound files (OLE structured storage) as described by
// Microsoft's [MS-CFB]: the container of legacy Office documents (.doc, .xls,
// .ppt), Outlook messages (.msg) and installer packages (.msi). Versions 3
// (512-byte sectors) and 4 (4096-byte sectors) are supported.
//
// A compound file is a tree of storages, which are like directories, and
// streams, which are like files. Reader.Root returns the root storage, and
// every storage can be listed and searched the same way, so a message stored
// inside another message is read like a file of its own.
//
// The whole structure is checked when the Reader is made (WithRecovery reads
// files that fail): no sector belongs to two chains, no chain or directory tree
// loops, and the limits hold. Stream content is read only when asked for. A Reader, its entries and separately
// opened streams may be used from several goroutines at once.
//
// A Writer builds a new file from its storages and streams, or from storages
// copied out of a Reader, and writes it in one pass. Names it refuses are
// reported with errors matching fs.ErrInvalid, names already taken with
// fs.ErrExist.
//
// Nothing in this package touches the file system except OpenFile.
package cfb
