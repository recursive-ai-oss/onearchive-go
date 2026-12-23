package zstd

// DefaultMaxWindowSize is the largest window a frame may declare unless
// Limits.MaxWindowSize says otherwise: 128 MiB, the largest that this package
// writes at any level, and the zstd tool's default too. A decoder's memory
// grows with the content it has decoded, not with what a frame declares.
const DefaultMaxWindowSize = 128 << 20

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
	// A frame of repeated bytes expands without bound in ordinary use, so the
	// ratio is judged only when the caller asks for it.
	if c.limits.MaxExpansionRatio == 0 {
		c.limits.MaxExpansionRatio = Unlimited
	}
	return c
}

// WithLimits sets the limits. MaxTotalSize (default 1 GiB) bounds the output of
// all frames together, and MaxWindowSize (default 128 MiB) the window a frame may
// declare, which for a single-segment frame is its whole content; raise it to
// read frames written with long windows. MaxExpansionRatio applies only if set.
// In every field 0 means the default and Unlimited means no limit.
func WithLimits(l Limits) ReaderOption {
	return func(c *readerConfig) { c.limits = l }
}

// WithoutChecksum skips the verification of content checksums.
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
