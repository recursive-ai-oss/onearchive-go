# Compound files

Package `cfb` reads and writes compound files (MS-CFB): the container of .doc,
.xls, .ppt, .msg and .msi files. It gives storages (directories) and streams
(files); what the bytes inside mean is up to the document format.

## Write

```go
var out bytes.Buffer
w := cfb.NewWriter(&out)
mail, err := w.Root().CreateStorage("Message", cfb.Metadata{})
if err != nil {
	log.Fatal(err)
}
if err := mail.Add("Subject", []byte("Hello")); err != nil {
	log.Fatal(err)
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}
```

The file is written by `Close`. The same entries give the same bytes whatever
order they are added in, except for large streams added with `AddFunc`.

## Read

```go
r, err := cfb.OpenBytes(out.Bytes()) // or cfb.OpenFile(path)
if err != nil {
	log.Fatal(err)
}
for path, e := range r.Root().All() {
	fmt.Println(path, e.Type, e.Size)
}
stream, err := r.Root().OpenStream("Message/Subject")
if err != nil {
	log.Fatal(err)
}
subject, err := io.ReadAll(stream)
if err != nil {
	log.Fatal(err)
}
fmt.Printf("%s\n", subject)
```

A stream is an `*io.SectionReader`, so it seeks and has nothing to close. Every
storage works like a root, with `Child`, `Lookup` and `All` relative to it, and
several goroutines may read at once. The whole structure is checked on opening.

## Copy a storage

There is no editing in place: write a new file and copy what you keep.
`CopyFrom` copies a storage's content, its class ID, state bits and times
included.

```go
var edited bytes.Buffer
w2 := cfb.NewWriter(&edited)
message, ok := r.Root().Child("Message")
if !ok {
	log.Fatal("no message")
}
if err := w2.Root().CopyFrom(message); err != nil { // the message becomes the root
	log.Fatal(err)
}
if err := w2.Close(); err != nil {
	log.Fatal(err)
}
```

## Damaged files

`cfb.WithRecovery` reads files that fail the checks and `Reader.Damage` lists
each repair. As with [zip](zip.md#recovery), if `WithMaxRecoveryBytes` runs out
both a `Reader` and an error are returned.
