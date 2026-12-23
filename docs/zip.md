# Zip in depth

Package `zip` gives everything the format records. It reads and writes Store,
Deflate, Deflate64, BZip2, LZMA, Zstandard, XZ and PPMd entries, with nothing to
register.

## Read

```go
r, err := zip.OpenFile("upload.zip")
if err != nil {
	log.Fatal(err)
}
defer r.Close()
for e, err := range r.Entries() {
	if err != nil {
		log.Fatal(err)
	}
	data, err := e.Append(nil) // or e.Open() for a stream
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(e.Name, e.Method, len(data))
}
```

Different entries of one `Reader` can be read at the same time.
`WithLazyDirectory` reads the directory as you iterate, so memory does not grow
with the number of entries; more than 100,000 also needs `WithLimits`.
`NewStreamReader` reads forward from input that can't seek. It sees only the
local headers: no comments or attributes, and no check against the directory.

## Write

**The zero `Method` stores without compressing.** Set `zip.Deflate` for an
ordinary entry.

```go
var out bytes.Buffer
w := zip.NewWriter(&out)

// A whole entry.
h := &zip.Header{Name: "a.txt", Method: zip.Deflate}
if err := w.Add(h, []byte("first\n")); err != nil {
	log.Fatal(err)
}
// A streamed one.
f, err := w.Create(&zip.Header{Name: "b.txt", Method: zip.Deflate})
if err != nil {
	log.Fatal(err)
}
if _, err := io.WriteString(f, "second\n"); err != nil {
	log.Fatal(err)
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}
```

Entries are written in the order of the calls, and times come only from the
header. `Add` knows the sizes and writes no data descriptor. `Create` writes one
when the output can't seek. ZIP64 is used only where a size, offset or count
needs it; an entry of undeclared length that may reach 4 GiB needs
`WithZip64(zip.Zip64Always)`.

## Raw copy

`Copy` moves an entry to another archive with its compressed bytes unchanged.
Nothing is decompressed and no password is needed. `Entry.OpenRaw` and
`Writer.CreateRaw` do the same by hand.

```go
r, err := zip.OpenFile("upload.zip")
if err != nil {
	log.Fatal(err)
}
defer r.Close()
var out bytes.Buffer
w := zip.NewWriter(&out)
for e, err := range r.Entries() {
	if err != nil {
		log.Fatal(err)
	}
	if e.Name != "report.txt" { // leave one out
		if err := w.Copy(e); err != nil {
			log.Fatal(err)
		}
	}
}
if err := w.Close(); err != nil {
	log.Fatal(err)
}
```

## Encryption

`WithEncryption` encrypts what `Create` and `Add` write with WinZip AES. Names,
sizes and times stay readable. The old ZipCrypto is broken, so it is read but
never written.

```go
var out bytes.Buffer
w := zip.NewWriter(&out, zip.WithEncryption(zip.AES256, "correct horse"))
err := w.Add(&zip.Header{Name: "a.txt", Method: zip.Deflate}, []byte("secret\n"))
if err := errors.Join(err, w.Close()); err != nil {
	log.Fatal(err)
}

r, err := zip.OpenBytes(out.Bytes(), zip.WithPassword("correct horse"))
if err != nil {
	log.Fatal(err)
}
for e, err := range r.Entries() {
	if err != nil {
		log.Fatal(err)
	}
	data, err := e.Append(nil) // a PasswordError if the password is wrong
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s", data)
}
```

## Recovery

`WithRecovery` finds entries from their local headers when the central
directory is damaged or gone, and `Damage` says what was wrong.

```go
r, err := zip.OpenFile("damaged.zip", zip.WithRecovery())
if r != nil { // there can be a Reader beside an error
	defer r.Close()
}
if err != nil {
	log.Fatal(err)
}
for _, d := range r.Damage() {
	fmt.Println(d.Err) // d also has Kind, Name, Offset and Length
}
```

A scan that passes `WithMaxRecoveryBytes` returns both the entries found so far
and an error matching `ErrLimit`; checking the error alone is enough if you want
only complete results. The limit covers the bytes passed over and those read to
prove that an entry is whole, so a small one finds little. Damage met while reading an entry is added to the list
later.
