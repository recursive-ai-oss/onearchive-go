package onearchive

import "bytes"

// notRead names the format of data that is recognised but that this package
// does not read yet, or returns "".
func notRead(head []byte) string {
	for _, f := range []struct{ magic, name string }{
		{"7z\xbc\xaf\x27\x1c", "7z archives"},
		{"MSCF", "cabinet files"},
		{"Rar!\x1a\x07", "RAR archives"},
		{"!<arch>\n", "ar archives"},
		{"070701", "cpio archives"},
		{"070702", "cpio archives"},
		{"070707", "cpio archives"},
		{"\x28\xb5\x2f\xfd", "Zstandard compression"},
		{"BZh", "bzip2 compression"},
		{"\xfd7zXZ\x00", "xz compression"},
		{"LZIP", "lzip compression"},
	} {
		if bytes.HasPrefix(head, []byte(f.magic)) {
			return f.name
		}
	}
	return ""
}

// notReadByName is notRead for formats whose first bytes do not tell.
func notReadByName(ext string) string {
	if ext == ".iso" {
		return "ISO 9660 images"
	}
	return ""
}
