package docs_test

import (
	"errors"
	"fmt"
	"io"
	"log"

	"recursiveai.org/go/onearchive"
)

func Example_extractOptions() {
	defer sandbox()()

	res, err := onearchive.Extract("upload.zip", "out",
		onearchive.WithLimits(onearchive.Limits{MaxTotalSize: 100 << 20, MaxEntries: 1000}),
		onearchive.WithSymlinks(onearchive.LinkSkip),
		onearchive.WithExisting(onearchive.ExistingSkip))
	var unsafe *onearchive.UnsafePathError
	var over *onearchive.LimitError
	switch {
	case errors.As(err, &unsafe):
		fmt.Println("refused", unsafe.Entry, unsafe.Rule)
	case errors.As(err, &over):
		fmt.Println("too large:", over.Limit, "is", over.Max)
	case err != nil:
		log.Fatal(err)
	}
	fmt.Println(res.Extracted, "written,", res.Skipped, "skipped")
	// Output: 2 written, 0 skipped
}

func Example_password() {
	defer sandbox()()
	w, err := onearchive.Create("secret.zip", onearchive.WithPassword("correct horse"))
	check(err)
	check(w.Add(&onearchive.Entry{Name: "report.txt"}, []byte("confidential\n")))
	check(w.Close())

	a, err := onearchive.Open("secret.zip", onearchive.WithPassword("correct horse"))
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	rc, err := a.OpenName("report.txt")
	if errors.Is(err, onearchive.ErrPassword) {
		log.Fatal("wrong password")
	} else if err != nil {
		log.Fatal(err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
	// Output: confidential
}

func Example_list() {
	defer sandbox()()

	a, err := onearchive.Open("backup.tar.gz")
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	for e, err := range a.Entries() {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(e.Type, e.Name, e.Size)
	}
	// Output:
	// file report.txt 17
	// file notes/todo.txt 15
}

func Example_recover() {
	defer sandbox()()

	a, err := onearchive.Open("damaged.zip", onearchive.WithRecovery())
	if err != nil {
		log.Fatal(err)
	}
	defer a.Close()
	res, err := a.Extract("out")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Extracted, "written,", res.Damaged, "of them damaged")
	for _, d := range res.Damage {
		fmt.Println("found:", d.Kind)
	}
	// Output:
	// 2 written, 1 of them damaged
	// found: directory
	// found: truncated
}
