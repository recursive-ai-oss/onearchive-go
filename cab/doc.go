// Package cab reads Microsoft cabinet files ([MS-CAB]): stored, MSZIP and LZX
// folders. Quantum folders are listed but cannot be read, and neither can files
// that continue into another cabinet of a set. There is no writer.
//
// The files of a folder are compressed as one stream. A Reader decodes a folder
// from its start and keeps its place, so reading the files in the order they are
// listed decodes each folder once, while going back decodes it again. Listing
// a cabinet whose order or gaps would make that cost much more than its files
// hold is a MaxTotalSize error.
//
// Names are reported as stored, with '\' turned into '/', and nothing is applied
// to the file system: a name such as "../x" is returned as it is. Only OpenFile
// touches the file system.
package cab
