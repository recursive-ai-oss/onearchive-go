package rar_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"recursiveai.org/go/onearchive/internal/closetest"
	"recursiveai.org/go/onearchive/rar"
)

func TestEntryCloseRace(t *testing.T) {
	data := archive(file{name: "a", data: strings.Repeat("content ", 1000)})
	for name, src := range map[string]func() *rar.Reader{
		"at any offset": func() *rar.Reader {
			return rar.OpenBytes(data)
		},
		"forward": func() *rar.Reader { return rar.NewReader(struct{ io.Reader }{bytes.NewReader(data)}) },
	} {
		t.Run(name, func(t *testing.T) {
			closetest.Race(t, func() io.ReadCloser {
				e, err := src().Next()
				if err != nil {
					t.Fatal(err)
				}
				rc, err := e.Open()
				if err != nil {
					t.Fatal(err)
				}
				return rc
			})
		})
	}
}
