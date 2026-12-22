package lz4

// DefaultMaxBlockSize is the largest block a frame may declare unless
// Limits.MaxWindowSize says otherwise.
const DefaultMaxBlockSize = 8 << 20

// DefaultMaxSkippableSize is the largest skippable frame accepted by default.
const DefaultMaxSkippableSize = 1 << 20

type readerConfig struct {
	limits       Limits
	skipChecksum bool
	dict         *Dictionary
	dicts        []*Dictionary
	skippable    func(variant int, data []byte) error
	maxSkippable int64
	single       bool
}

// ReaderOption configures decompression.
type ReaderOption func(*readerConfig)

func newReaderConfig(opts []ReaderOption) readerConfig {
	var c readerConfig
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithLimits sets the limits. For frames, MaxTotalSize (default 1 GiB) bounds
// the output of all frames together, MaxWindowSize (default 8 MiB) the block
// size a frame may declare, legacy frames counting as 8 MiB, and
// MaxExpansionRatio applies. The block functions use MaxTotalSize only, with a
// default of 64 MiB.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithoutChecksum skips the verification of block and content checksums. Header
// checksums are always verified.
func WithoutChecksum() ReaderOption {
	return func(c *readerConfig) { c.skipChecksum = true }
}

// WithSingleFrame makes a Reader return io.EOF at the end of a frame, without
// looking at what follows; Next moves on to the following frame. Decompress
// with it returns the first frame only and ignores the rest.
//
// Skippable frames are not what it stops at. Those in front of a frame are
// consumed on the way to it, and handed to the handler of
// WithSkippableHandler; those behind a frame are left unread until Next.
//
// The Reader asks the underlying reader for no more than the bytes of the
// frame, so what follows is still there to read from it, and needs nothing of
// it but Read. It reads in small pieces: to buffer a file or a connection, pass
// a bufio.Reader and read what follows from that bufio.Reader.
//
// A legacy frame has no end mark. It ends with its first block of less than
// 8 MiB, and nothing more is read. Only if its last block is exactly 8 MiB does
// the Reader read the 4 bytes behind it to see that it has ended; if they start
// another frame, Next still finds it.
func WithSingleFrame() ReaderOption {
	return func(c *readerConfig) { c.single = true }
}

// WithDictionary sets the default dictionary: the one for frames that name no
// dictionary, and for frames naming its id, or any id if its own is 0.
func WithDictionary(d *Dictionary) ReaderOption {
	return func(c *readerConfig) { c.dict = d }
}

// WithDictionaries adds dictionaries chosen by the id a frame names. They are
// never used for a frame that names none.
func WithDictionaries(d ...*Dictionary) ReaderOption {
	return func(c *readerConfig) { c.dicts = append(c.dicts, d...) }
}

// WithSkippableHandler passes the content of each skippable frame to handle,
// with the low four bits of its magic number. data is only valid during the
// call. An error from handle stops decompression and is returned. Without a
// handler skippable frames are discarded.
func WithSkippableHandler(handle func(variant int, data []byte) error) ReaderOption {
	return func(c *readerConfig) { c.skippable = handle }
}

// WithMaxSkippableSize bounds the content of a skippable frame passed to a
// handler; without one, frames of any size are discarded unread. Zero means DefaultMaxSkippableSize, a negative value no limit.
func WithMaxSkippableSize(n int64) ReaderOption {
	return func(c *readerConfig) { c.maxSkippable = n }
}

type writerConfig struct {
	blockSize      int
	linked         bool
	blockChecksum  bool
	noChecksum     bool
	noContentSize  bool
	hasContentSize bool
	contentSize    int64
	dict           *Dictionary
}

// WriterOption configures compression.
type WriterOption func(*writerConfig)

func newWriterConfig(opts []WriterOption) writerConfig {
	c := writerConfig{blockSize: 4 << 20}
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithBlockSize sets the largest decoded size of a frame's blocks: 64 KiB,
// 256 KiB, 1 MiB or 4 MiB, the default. Any other value is an error from the
// function taking the option. A Writer holds up to one block of input.
func WithBlockSize(n int) WriterOption {
	return func(c *writerConfig) { c.blockSize = n }
}

// WithLinkedBlocks lets each block refer to the 64 KiB before it, which makes
// small blocks compress better but not decodable on their own. By default
// blocks are independent.
func WithLinkedBlocks() WriterOption {
	return func(c *writerConfig) { c.linked = true }
}

// WithBlockChecksum adds a checksum after every block.
func WithBlockChecksum() WriterOption {
	return func(c *writerConfig) { c.blockChecksum = true }
}

// WithoutContentChecksum leaves out the checksum of the whole content that
// frames carry by default.
func WithoutContentChecksum() WriterOption {
	return func(c *writerConfig) { c.noChecksum = true }
}

// WithContentSize declares the length of the content of each frame, which is
// written in its header. Writing more, or closing after less, fails with
// ErrContentSize. A Writer declares no size by default.
func WithContentSize(n int64) WriterOption {
	return func(c *writerConfig) { c.contentSize, c.hasContentSize = n, true }
}

// WithoutContentSize stops Compress from writing the content size, which it
// does by default because it knows it.
func WithoutContentSize() WriterOption {
	return func(c *writerConfig) { c.noContentSize = true }
}

// WithWriterDictionary compresses with a dictionary. The reader needs the same
// one.
func WithWriterDictionary(d *Dictionary) WriterOption {
	return func(c *writerConfig) { c.dict = d }
}
