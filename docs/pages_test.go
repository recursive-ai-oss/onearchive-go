// The tests of this directory run the code of README.md and of the pages here.
package docs_test

import (
	"go/doc"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	codeBlock = regexp.MustCompile("(?ms)^```go\n(.*?)^```$")
	localLink = regexp.MustCompile(`\]\(([^)#]+)(?:#[^)]*)?\)`)
)

// Every Go block of the pages is a part of an example of this directory, and
// every relative link leads to a file.
func TestPages(t *testing.T) {
	pages, err := filepath.Glob("*.md")
	if err != nil {
		t.Fatal(err)
	}
	pages = append(pages, "../README.md", "../CHANGELOG.md")
	tests, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}

	var examples []string
	fset := token.NewFileSet()
	for _, name := range tests {
		src := read(t, name)
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range doc.Examples(f) {
			// Without an output comment an example is compiled and not run.
			if e.Output == "" && !e.EmptyOutput {
				t.Errorf("%s: Example%s does not run", name, e.Name)
			}
		}
		for _, d := range f.Decls {
			from, to := fset.Position(d.Pos()).Offset, fset.Position(d.End()).Offset
			if text := src[from:to]; strings.HasPrefix(text, "func Example") {
				examples = append(examples, strings.ReplaceAll(text, "\n\t", "\n"))
			}
		}
	}

	for _, page := range pages {
		text := read(t, page)
		for _, m := range codeBlock.FindAllStringSubmatch(text, -1) {
			if !contains(examples, "\n"+m[1]) {
				t.Errorf("%s: no example has this block:\n%s", page, m[1])
			}
		}
		for _, m := range localLink.FindAllStringSubmatch(text, -1) {
			if strings.Contains(m[1], "://") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(page), m[1])); err != nil {
				t.Errorf("%s: broken link: %v", page, err)
			}
		}
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	// Git may check files out with CRLF line ends on Windows.
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func contains(examples []string, block string) bool {
	for _, e := range examples {
		if strings.Contains(e, block) {
			return true
		}
	}
	return false
}
