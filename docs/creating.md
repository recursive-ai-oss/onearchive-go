# Creating archives

`onearchive.Create` takes the format and compression from the file name:
`.tar`, `.zip`, `.7z`, `.cpio`, `.a` or `.ar`, `.iso`, `.cfb`, each but `.cfb`
optionally inside `.gz`, `.bz2`, `.xz`, `.lz`, `.lz4`, `.zst`, `.br` or `.lzma`
(short forms such as `.tgz` work too). A name with only a compression extension
makes one compressed file.

The output is written beside the target under a temporary name and takes its
place only when `Close` succeeds. Defer `Discard` so that an early return leaves
nothing behind.

## Files, file systems, bytes and readers

`NewWriter` writes to any `io.Writer`; give it the format.

```go
var out bytes.Buffer
w, err := onearchive.NewWriter(&out,
	onearchive.WithFormat(onearchive.FormatZip), onearchive.WithLevel(9))
if err != nil {
	log.Fatal(err)
}
err = errors.Join(
	w.AddPath("photos", "pictures"), // a file or a tree from disk, renamed
	w.AddFS(fstest.MapFS{"config.json": {Data: []byte("{}")}}),
	w.Add(&onearchive.Entry{Name: "hello.txt"}, []byte("hello\n")),
	w.AddFrom(&onearchive.Entry{Name: "log.txt"}, strings.NewReader("started\n")),
	w.Close())
if err != nil {
	log.Fatal(err)
}
```

`WithLevel` is on the scale of whatever compresses: the compression around the
archive, or else the entries of a zip or the content of a 7z. `WithZipMethod`
chooses a zip's method. `WithPassword` encrypts a zip or a 7z with AES-256; a
zip's names stay readable. Other formats can't be encrypted.

Each format's own writer options pass through, for example
`WithTarWriterOptions` and `WithSevenZipWriterOptions`.

## Convert or rewrite

`Writer.Copy` takes entries from an opened archive. Within one format it keeps
what the format records, and zip entries are copied without recompressing them.

```go
a, err := onearchive.Open("backup.tar.gz")
if err != nil {
	log.Fatal(err)
}
defer a.Close()
w, err := onearchive.Create("backup.7z")
if err != nil {
	log.Fatal(err)
}
defer w.Discard()
for e, err := range a.Entries() {
	if err != nil {
		log.Fatal(err)
	}
	if err := w.Copy(e); err != nil {
		log.Fatal(err)
	}
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}
```

Not everything fits in every format. An entry the format cannot hold matches
`onearchive.ErrHeader` and leaves the writer usable; `Copy`'s documentation
lists what each format keeps.
