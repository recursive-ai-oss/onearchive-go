package cpio

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
)

// Entries of one reader may be read at the same time.
func TestConcurrentReads(t *testing.T) {
	var data [][]byte
	for i := range 20 {
		data = append(data, bytes.Repeat([]byte{byte(i), 'x', byte(i * 7)}, 1000+i))
	}
	var b bytes.Buffer
	w := NewWriter(&b)
	for i, d := range data {
		if err := w.Add(&Header{Name: fmt.Sprintf("a-rather-long-file-name-%02d", i)}, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := OpenBytes(b.Bytes())
	var entries []*Entry
	for e, err := range r.Entries() {
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	if len(entries) != len(data) {
		t.Fatal(len(entries), "entries")
	}
	var wg sync.WaitGroup
	for range 4 {
		for i, e := range entries {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got, err := e.Append(nil); err != nil || !bytes.Equal(got, data[i]) {
					t.Error(i, err)
				}
			}()
		}
	}
	wg.Wait()
}
