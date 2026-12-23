# Reproducible output

The same calls, the same input and the same version of this module give the same
bytes on every operating system and processor. The clock is never read, the
number of processors never matters, and neither does how you split your writes,
except where `Flush` is part of the format. A new version may produce different
bytes.

Four things can differ, each with a setting:

**Files read from disk.** `AddPath` and `AddFS` take permissions and times from
the files. `WithNormalized` sorts the entries, sets every time to one you choose,
clears owners and reduces permissions to executable or not. Windows has no
executable bit, so a tree with executables still differs there.

```go
var first, second bytes.Buffer
for _, out := range []*bytes.Buffer{&first, &second} {
	w, err := onearchive.NewWriter(out,
		onearchive.WithFormat(onearchive.FormatTar),
		onearchive.WithCompression(onearchive.Gzip),
		onearchive.WithNormalized(time.Time{}))
	if err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(w.AddPath("photos", ""), w.Close()); err != nil {
		log.Fatal(err)
	}
	// Touching a file changes nothing.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes("photos/cat.jpg", later, later); err != nil {
		log.Fatal(err)
	}
}
fmt.Println(bytes.Equal(first.Bytes(), second.Bytes()))
```

**Encryption** uses random salts and initialisation vectors. `WithRandom` in
`zip` and `sevenzip` replaces the source, for tests; reusing random bytes for
real data weakens the encryption.

**Zip output that can't seek.** A file can be patched after an entry is written;
a pipe or buffer can't, so a data descriptor follows the data instead. This
applies to `zip.Writer.Create`, and in `onearchive` to entries over 4 MiB or of
unknown length. `zip.WithDataDescriptors(zip.DescriptorAlways)` gives the same
bytes on every kind of output.

**Parallel job sizes.** In `zstd` and `lzma`, the job size you set changes the
output. The number of workers never does.
