package onearchive

import "bytes"

// notRead names the format of data that is recognised but that this package
// does not read yet, or returns "".
func notRead(head []byte) string {
	for _, f := range []struct{ magic, name string }{
		{"7z\xbc\xaf\x27\x1c", "7z archives"},
		{"\xfd7zXZ\x00", "xz compression"},
		{"LZIP", "lzip compression"},
	} {
		if bytes.HasPrefix(head, []byte(f.magic)) {
			return f.name
		}
	}
	return ""
}
