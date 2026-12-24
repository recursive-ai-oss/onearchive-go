package tar

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// Extended headers are no entry's content: beyond 2048 bytes for each entry
// they count, four times over, against MaxTotalSize.
func TestHeadersAreCounted(t *testing.T) {
	archive := func(entries, attribute int) []byte {
		var b bytes.Buffer
		w := NewWriter(&b)
		for range entries {
			err := w.Add(&Header{Name: "f", PaxRecords: map[string]string{"SCHILY.xattr.user.a": strings.Repeat("v", attribute)}}, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	count := func(b []byte) (n int, err error) {
		r := OpenBytes(b, WithLimits(Limits{MaxTotalSize: 100_000}))
		for {
			if _, err = r.Next(); err != nil {
				return n, err
			}
			n++
		}
	}
	// A header block and 1024 to 1536 bytes of records are free.
	if n, err := count(archive(1000, 1000)); n != 1000 || err != io.EOF {
		t.Errorf("ordinary attributes: %d entries, %v", n, err)
	}
	// 512 and 4096 bytes, 2560 of them beyond the free ones: 10240 an entry.
	n, err := count(archive(100, 3900))
	var l *LimitError
	if !errors.As(err, &l) || l.Limit != "MaxTotalSize" || n != 9 || l.Value != 102_400 {
		t.Errorf("%d entries, %v", n, err)
	}
}
