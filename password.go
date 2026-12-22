package onearchive

// PasswordOption gives the password of an encrypted archive: an Option for
// reading one and a CreateOption for making one.
type PasswordOption interface {
	Option
	CreateOption
}

type passwordOption string

func (p passwordOption) apply(c *config)             { c.password = string(p) }
func (p passwordOption) applyCreate(c *createConfig) { c.password, c.passwordSet = string(p), true }
func (passwordOption) reading()                      {}
func (passwordOption) openingOnly()                  {}

// WithPassword sets the password of zip and 7z archives; other formats are read
// without one. An empty password, the default, is none. It takes effect at
// opening, and overrides a password among the format's own options.
//
// Reading, it opens encrypted content. A 7z archive whose header is encrypted,
// as they are by default, cannot be opened without it; else entries are listed
// and reading an encrypted one without the password is a PasswordError. The
// target of a symbolic link in a 7z is encrypted content: without the password
// extraction refuses the link.
//
// Creating, zip entries are encrypted with AES-256, and names stay readable; a
// 7z is encrypted with AES-256, header included. Other formats cannot be
// encrypted and are refused. An empty password is refused too, with an error
// matching fs.ErrInvalid: it is what an unset variable gives, and would leave
// the content readable.
func WithPassword(password string) PasswordOption { return passwordOption(password) }
