package deflate64

import "recursiveai.org/go/onearchive/internal/core"

// Errors shared by all onearchive packages; match them with errors.Is.
var (
	// ErrFormat: the data is not valid Deflate64, or is truncated.
	ErrFormat = core.ErrFormat
	// ErrLimit: the input needs more than a configured limit allows.
	ErrLimit = core.ErrLimit
)

// The typed errors behind the sentinels; get their details with errors.As.
type (
	// FormatError matches ErrFormat, and io.ErrUnexpectedEOF for truncated
	// data.
	FormatError = core.FormatError
	// LimitError matches ErrLimit.
	LimitError = core.LimitError
	// Limits bounds what input may make a reader do; see WithLimits.
	Limits = core.Limits
)

// Unlimited, as the value of a limit, switches it off.
const Unlimited = core.Unlimited
