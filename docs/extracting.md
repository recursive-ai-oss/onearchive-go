# Opening and extracting safely

## Extract

`onearchive.Extract` writes an archive into a directory. Its defaults suit an
archive from a stranger; options tighten or loosen them.

```go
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
```

The first entry that breaks a rule ends the extraction. The result counts what
was done up to then, so it is meaningful beside an error. A file that was not
written completely is removed; files written before it stay. A compressed
archive such as `.tar.gz` is checked as a whole only at its end, so **after an
error, don't trust what was extracted**.

| Rule | Refused by default | To allow or pass over |
|---|---|---|
| `path-traversal`, `absolute-path` | names that lead outside the directory | `WithSanitizedPaths` removes the offending parts |
| `invalid-name` | empty names, NUL bytes, and on Windows names that are not file names there | leave them out with `WithFilter` |
| `link-escape` | symbolic links that point outside | `WithSymlinks(LinkSkip)` or `LinkUnsafe` |
| `link-write-through` | writing through a symbolic link | `WithWriteThroughSymlinks` |
| `hardlink-target` | hard links to a file this extraction did not write | `WithSkipHardLinks` |
| `special-file` | devices, FIFOs, sockets | `WithSkipSpecialFiles` (they are never created) |
| `existing-file` | replacing what is there | `WithExisting(ExistingSkip)` or `ExistingOverwrite` |

`LinkUnsafe` together with `WithWriteThroughSymlinks` lets an archive write
anywhere the process can. Setuid, setgid and sticky bits are dropped unless
`WithSpecialModeBits` is given, and owners are not restored. The rules cover
what the archive holds and what is on disk, not another process changing the
directory during the extraction.

## Limits

| `Limits` field | Default |
|---|---|
| `MaxEntries`, and apart from it the directories made only for entries' paths | 100,000 |
| `MaxTotalSize` | 1 GiB |
| `MaxEntrySize` | only `MaxTotalSize` |
| `MaxExpansionRatio` | 1000, for compressed archives and zip entries, once output passes 32 MiB |
| `MaxNameLength`, `MaxNameDepth` | 4096 bytes, 64 components |
| `MaxWindowSize`, `MaxMemory` | each format's own |

Zero means the default and `onearchive.Unlimited` means none.
`onearchive.LargeArchiveLimits()` raises the entry count and total size for large
archives you trust, such as mail exports.

## Passwords

`WithPassword` opens encrypted zip and 7z archives.

```go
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
```

A zip lists its names without a password, so listing proves nothing about it. A
7z usually encrypts its header too and then can't be opened without the
password; one that does not lists like a zip. 7z stores nothing to check a
password against: a wrong one shows as content that does not decode, reported as
a `PasswordError`.

## Read without extracting

`Open` recognises the format and gives the entries of any of them.

```go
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
```

Names are reported as stored and may be absolute or hold `..`: check them before
building a path from one. `OpenName` reads from the start on every call, so use
`Entries` to read many files. `OpenBytes` takes a `[]byte`, `NewReader` an
`io.ReaderAt`, and `NewStreamReader` an `io.Reader`, whose entries can be read
once, in order. A zip read that way records no permissions or symbolic links.

## Damaged archives

`WithRecovery` reads what it can of a damaged zip or compound file. It is off by
default, and it succeeding does not mean nothing was lost.

```go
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
```

`res.Damaged` counts damaged files. `res.Damage` lists what is wrong with the
archive itself, and entries may be missing whenever it is not empty.
`WithDamagedEntries` chooses whether a damaged file is kept as far as it could
be read (the default), skipped, or ends the extraction.
