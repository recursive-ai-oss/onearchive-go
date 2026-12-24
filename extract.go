package onearchive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"recursiveai.org/go/onearchive/internal/core"
	"recursiveai.org/go/onearchive/zip"
)

// The rules of UnsafePathError.Rule.
const (
	// RulePathTraversal: the name holds "..".
	RulePathTraversal = "path-traversal"
	// RuleAbsolutePath: the name starts at a root or a drive.
	RuleAbsolutePath = "absolute-path"
	// RuleInvalidName: the name is empty, holds NUL, names the target
	// directory for something that is not one, or on Windows is not a file
	// name there.
	RuleInvalidName = "invalid-name"
	// RuleLinkEscape: a symbolic link would lead outside the target.
	RuleLinkEscape = "link-escape"
	// RuleLinkWriteThrough: the entry would be written through a symbolic
	// link.
	RuleLinkWriteThrough = "link-write-through"
	// RuleHardlinkTarget: a hard link does not name a file this extraction
	// wrote.
	RuleHardlinkTarget = "hardlink-target"
	// RuleSpecialFile: a device, FIFO or socket.
	RuleSpecialFile = "special-file"
	// RuleExistingFile: the destination exists, or a file is where a directory
	// is needed.
	RuleExistingFile = "existing-file"
)

// ExtractResult counts what an extraction did.
type ExtractResult struct {
	Extracted int   // entries written
	Skipped   int   // entries left out by a filter or policy
	Bytes     int64 // file content written, holes of sparse files included
	// Damaged counts the damaged files met, whatever was done with them, and
	// DamagedNames gives the names of the first 1000.
	Damaged      int
	DamagedNames []string
	// Damage is what recovery found wrong with the archive itself, as
	// Archive.Damage gives it. Entries may be missing when it is not empty,
	// even though Damaged is zero.
	Damage []Damage
}

// Extract extracts the archive in the named file into dir, which is created if
// needed. See Archive.ExtractContext.
func Extract(path, dir string, opts ...ExtractOption) (ExtractResult, error) {
	return ExtractContext(context.Background(), path, dir, opts...)
}

// ExtractContext is Extract, stopping with ctx's error once ctx is done.
func ExtractContext(ctx context.Context, path, dir string, opts ...ExtractOption) (ExtractResult, error) {
	if err := ctx.Err(); err != nil {
		return ExtractResult{}, err
	}
	var open []Option
	for _, o := range opts {
		if r, ok := o.(Option); ok {
			open = append(open, r)
		}
	}
	a, err := Open(path, open...)
	if err != nil {
		return ExtractResult{}, err
	}
	defer a.Close()
	return a.extract(ctx, dir, opts)
}

// Extract is ExtractContext without a context.
func (a *Archive) Extract(dir string, opts ...ExtractOption) (ExtractResult, error) {
	return a.ExtractContext(context.Background(), dir, opts...)
}

// ExtractContext extracts every entry into dir, which is created if needed and
// may be a symbolic link to a directory.
//
// By default nothing is written outside dir and nothing that exists is
// replaced, nor are the mode and times of a directory that exists changed. An
// entry that breaks one of these rules ends the extraction with an
// *UnsafePathError, which names the entry and the rule; the options loosen the
// rules one by one. A file that is not completely written, because of an error
// or because ctx is done, is removed; what was extracted before it stays. A
// compressed archive is checked as a whole only at its end, so damage in one can
// be found after the files it spoiled were written: after an error, do not
// trust what is there.
// Parent directories that the archive does not list are created. Modes and
// times of directories are applied at the end, and owners are not restored.
//
// The rules hold against what the archive contains and what is on disk when an
// entry is written, not against another process changing dir meanwhile.
//
// Of the Options only WithLimits can be given here. The others take effect when
// the archive is opened, and are refused with an error matching fs.ErrInvalid.
//
// The result counts what was done up to an error, if there is one. With
// WithRecovery, look at its Damaged and Damage too: an extraction that restores
// only part of an archive returns no error.
func (a *Archive) ExtractContext(ctx context.Context, dir string, opts ...ExtractOption) (ExtractResult, error) {
	for _, o := range opts {
		if _, ok := o.(openingOnly); ok {
			return ExtractResult{}, fmt.Errorf("onearchive: an option that takes effect at opening was given to Extract: %w", fs.ErrInvalid)
		}
	}
	return a.extract(ctx, dir, opts)
}

// extract is ExtractContext with the options that the Archive was opened with
// allowed among opts, as from a path.
func (a *Archive) extract(ctx context.Context, dir string, opts []ExtractOption) (result ExtractResult, err error) {
	cfg := a.cfg
	for _, o := range opts {
		o.apply(&cfg)
	}
	if err := cfg.checkPolicies(); err != nil {
		return ExtractResult{}, err
	}
	r, err := a.pass(ctx, cfg)
	if err != nil {
		return ExtractResult{}, err
	}

	x := &extractor{ctx: ctx, a: a, cfg: &cfg, format: a.format.String(), dirs: map[string]dirMeta{}, made: map[string]bool{},
		escape: cfg.writeThrough && cfg.symlinks == LinkUnsafe}
	if a.format == FormatTar || a.format == FormatCpio || a.format == FormatRar || a.format == FormatISO {
		x.files = map[string]written{}
	}
	if err := x.openTarget(dir); err != nil {
		return ExtractResult{}, err
	}
	defer x.root.Close()
	defer func() {
		if d, ok := r.(damageReporter); ok {
			result.Damage = d.damage()
		}
	}()
	for {
		e, err := r.next(ctx)
		if err == io.EOF {
			break
		}
		if err == nil {
			e.from = a
			err = x.entry(e)
		}
		if err != nil {
			// What was extracted stays, so its directories get their modes
			// here too; the first error is the one to report.
			x.finishDirs(context.WithoutCancel(ctx))
			return x.result, err
		}
	}
	return x.result, x.finishDirs(ctx)
}

func totalLimit(l Limits) int64 { return core.Resolve(l.MaxTotalSize, core.DefaultMaxTotalSize) }

type extractor struct {
	ctx    context.Context
	a      *Archive
	cfg    *config
	format string
	top    string // the target, with no symbolic links in it
	root   *os.Root
	escape bool               // links may lead outside the target and be written through
	files  map[string]written // by entry name, for hard links; nil if the format has none
	dirs   map[string]dirMeta // by physical path
	made   map[string]bool    // directories this extraction created
	buf    []byte
	result ExtractResult
	// implied counts the directories made only because a path needed them.
	implied int64
}

type written struct {
	path string
	info fs.FileInfo
}

type dirMeta struct {
	mode               fs.FileMode
	hasMode            bool
	modified, accessed time.Time
}

func (x *extractor) openTarget(dir string) error {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if x.top, err = filepath.EvalSymlinks(abs); err != nil {
		return err
	}
	x.root, err = os.OpenRoot(x.top)
	return err
}

func (x *extractor) refuse(e *Entry, rule string) error {
	return &UnsafePathError{Format: x.format, Entry: e.Name, Rule: rule}
}

// existing applies the policy to an entry whose destination cannot take it.
func (x *extractor) existing(e *Entry) error {
	if x.cfg.existing == ExistingSkip {
		x.result.Skipped++
		return nil
	}
	return x.refuse(e, RuleExistingFile)
}

// components splits an entry name into the file names it stands for. Both '/'
// and '\' separate them on every system; empty and "." ones are dropped.
func (x *extractor) components(e *Entry, name string) ([]string, string) {
	if strings.IndexByte(name, 0) >= 0 {
		return nil, RuleInvalidName
	}
	if name != "" && (name[0] == '/' || name[0] == '\\') && !x.cfg.sanitize {
		return nil, RuleAbsolutePath
	}
	var out []string
	for c := range strings.SplitSeq(strings.ReplaceAll(name, `\`, "/"), "/") {
		switch {
		case c == "" || c == ".":
		case c == "..":
			if !x.cfg.sanitize {
				return nil, RulePathTraversal
			}
		case len(out) == 0 && isDrive(c):
			if !x.cfg.sanitize {
				return nil, RuleAbsolutePath
			}
		case runtime.GOOS == "windows" && !windowsName(c):
			return nil, RuleInvalidName
		default:
			out = append(out, c)
		}
	}
	return out, ""
}

func isDrive(s string) bool {
	return len(s) == 2 && s[1] == ':' && (s[0]|0x20) >= 'a' && (s[0]|0x20) <= 'z'
}

// windowsName reports whether c names an ordinary file on Windows: no stream or
// wildcard characters, no trailing dot or space, and not a device.
func windowsName(c string) bool {
	if strings.ContainsAny(c, `<>:"|?*`) || strings.HasSuffix(c, ".") || strings.HasSuffix(c, " ") {
		return false
	}
	for _, r := range c {
		if r < 0x20 {
			return false
		}
	}
	base, _, _ := strings.Cut(c, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(base) >= 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		switch base[3:] {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "\u00b9", "\u00b2", "\u00b3":
			return false
		}
	}
	return true
}

func (x *extractor) entry(e *Entry) error {
	if err := x.ctx.Err(); err != nil {
		return err
	}
	if x.cfg.filter != nil && !x.cfg.filter(e) {
		x.result.Skipped++
		return nil
	}
	names, rule := x.components(e, e.Name)
	if rule != "" {
		return x.refuse(e, rule)
	}
	skip := false
	switch e.Type {
	case TypeSymlink:
		skip = x.cfg.symlinks == LinkSkip
	case TypeHardlink:
		skip = x.cfg.skipHard
	case TypeFile, TypeDir:
	default:
		if !x.cfg.skipSpecial {
			return x.refuse(e, RuleSpecialFile)
		}
		skip = true
	}
	// A link whose target recovery could not read cannot be made.
	lost := e.Damaged && e.Type == TypeSymlink && e.Linkname == ""
	if e.Damaged && e.Type == TypeFile || lost {
		x.countDamaged(e)
		skip = skip || lost
		switch x.cfg.damaged {
		case DamagedSkip:
			skip = true
		case DamagedFail:
			return &FormatError{Format: x.format, Entry: e.Name, Offset: -1, Expected: "an undamaged entry"}
		}
	}
	if skip {
		x.result.Skipped++
		return nil
	}
	if len(names) == 0 {
		// The target itself, whose own mode and time are left alone.
		if e.Type != TypeDir {
			return x.refuse(e, RuleInvalidName)
		}
		x.result.Extracted++
		return nil
	}

	var source written
	if e.Type == TypeHardlink {
		var ok bool
		if source, ok = x.linkSource(e); !ok {
			return x.refuse(e, RuleHardlinkTarget)
		}
	}

	parent, err := x.parent(e, names[:len(names)-1])
	if parent == "" || err != nil {
		return err
	}
	path := filepath.Join(parent, names[len(names)-1])
	switch e.Type {
	case TypeDir:
		return x.directory(e, path)
	case TypeSymlink:
		return x.symlink(e, parent, path)
	case TypeHardlink:
		return x.hardLink(e, names, source, path)
	}
	return x.file(e, names, path)
}

// inside returns the path of p relative to the target, if p is in it.
func (x *extractor) inside(p string) (string, bool) {
	rel, err := filepath.Rel(x.top, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// The operations that change the file system go through the os.Root of the
// target, which refuses to leave it, except where the options allow leaving.

func (x *extractor) lstat(p string) (fs.FileInfo, error) {
	if rel, ok := x.inside(p); ok {
		return x.root.Lstat(rel)
	}
	return os.Lstat(p)
}

func (x *extractor) mkdir(p string) error {
	if rel, ok := x.inside(p); ok {
		return x.made1(p, x.root.Mkdir(rel, 0o777))
	}
	return x.made1(p, os.Mkdir(p, 0o777))
}

func (x *extractor) made1(p string, err error) error {
	if err == nil {
		x.made[p] = true
	}
	return err
}

func (x *extractor) remove(p string) error {
	if rel, ok := x.inside(p); ok {
		return x.root.Remove(rel)
	}
	return os.Remove(p)
}

func (x *extractor) create(p string, perm fs.FileMode) (*os.File, error) {
	const flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if rel, ok := x.inside(p); ok {
		return x.root.OpenFile(rel, flags, perm)
	}
	return os.OpenFile(p, flags, perm)
}

// The ways a path can fail to tell where it leads.
var (
	errLinkLoop = errors.New("onearchive: too many symbolic links")
	errOpaque   = errors.New("onearchive: a link that cannot be followed")
)

// follow walks names from dir, a path with no symbolic links in it, resolving
// those it meets as the system would, and returns where they lead. What does
// not exist is taken as named.
func (x *extractor) follow(dir string, names []string) (string, error) {
	links := 0
	// What lies below a missing name is missing too: it is kept apart and
	// joined once, so that a long target costs no more than its length.
	var missing []string
	for len(names) > 0 {
		name := names[0]
		names = names[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(missing) > 0 {
				missing = missing[:len(missing)-1]
			} else {
				dir = filepath.Dir(dir)
			}
			continue
		}
		if len(missing) > 0 {
			missing = append(missing, name)
			continue
		}
		p := filepath.Join(dir, name)
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrPermission) {
			return "", err // it cannot be known where this leads
		}
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, name)
			continue
		}
		// Windows reports a junction, and other reparse points that lead
		// elsewhere, as irregular: where they lead is not known here.
		if err == nil && runtime.GOOS == "windows" && info.Mode()&fs.ModeIrregular != 0 {
			return "", errOpaque
		}
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			dir = p
			continue
		}
		if links++; links > 40 {
			return "", errLinkLoop
		}
		target, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if volume := filepath.VolumeName(target); filepath.IsAbs(target) {
			dir, target = volume+string(filepath.Separator), target[len(volume):]
		} else if target != "" && os.IsPathSeparator(target[0]) {
			// On Windows, the root of the volume the link is on.
			dir = filepath.VolumeName(dir) + string(filepath.Separator)
		}
		names = append(strings.Split(filepath.ToSlash(target), "/"), names...)
	}
	return filepath.Join(append([]string{dir}, missing...)...), nil
}

// parent returns the directory that names lead to from the target, creating
// what is missing. It returns "" and no error if the entry is to be skipped.
func (x *extractor) parent(e *Entry, names []string) (string, error) {
	dir := x.top
	for _, name := range names {
		p := filepath.Join(dir, name)
		info, err := x.lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := x.imply(e, p); err != nil {
				return "", err
			}
		case err != nil:
			return "", err
		case info.IsDir():
		case info.Mode()&fs.ModeSymlink != 0:
			if p, err = x.through(e, dir, name); p == "" || err != nil {
				return "", err
			}
		default:
			return "", x.existing(e)
		}
		dir = p
	}
	return dir, nil
}

// through returns the directory that the link name in dir leads to, if it may
// be written through, creating it if it is missing.
// imply makes a directory that no entry stands for but the path of e needs.
// There may be as many as the archive may hold entries: a small archive of deep
// paths could otherwise fill a file system.
func (x *extractor) imply(e *Entry, path string) error {
	if limit := core.Resolve(x.cfg.limits.MaxEntries, core.DefaultMaxEntries); x.implied >= limit {
		return &LimitError{Format: x.format, Entry: e.Name, Limit: "MaxEntries", Max: limit, Value: limit + 1}
	}
	x.implied++
	return x.mkdir(path)
}

func (x *extractor) through(e *Entry, dir, name string) (string, error) {
	if !x.cfg.writeThrough {
		return "", x.refuse(e, RuleLinkWriteThrough)
	}
	p, err := x.follow(dir, []string{name})
	if errors.Is(err, errLinkLoop) || errors.Is(err, errOpaque) {
		return "", x.refuse(e, RuleLinkWriteThrough)
	}
	if err != nil {
		return "", err
	}
	if _, ok := x.inside(p); !ok && !x.escape {
		return "", x.refuse(e, RuleLinkWriteThrough)
	}
	var missing []string
	for at := p; ; at = filepath.Dir(at) {
		info, err := x.lstat(at)
		if err == nil {
			if !info.IsDir() {
				return "", x.existing(e)
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || at == filepath.Dir(at) {
			return "", err
		}
		missing = append(missing, at)
	}
	for _, at := range slices.Backward(missing) {
		if err := x.imply(e, at); err != nil {
			return "", err
		}
	}
	return p, nil
}

// clear makes way at path for something that is not a directory. It reports
// false, with the policy's error if any, when the entry is not to be written.
func (x *extractor) clear(e *Entry, path string) (bool, error) {
	info, err := x.lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, err
	case x.cfg.existing != ExistingOverwrite:
		return false, x.existing(e)
	}
	if err := x.remove(path); err != nil {
		if info.IsDir() {
			return false, x.refuse(e, RuleExistingFile) // it has content
		}
		return false, err
	}
	return true, nil
}

func (x *extractor) directory(e *Entry, path string) error {
	info, err := x.lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = x.mkdir(path)
	case err != nil:
		return err
	case info.IsDir():
	case info.Mode()&fs.ModeSymlink != 0 && x.cfg.existing == ExistingRefuse:
		if path, err = x.through(e, filepath.Dir(path), filepath.Base(path)); path == "" || err != nil {
			return err
		}
	case x.cfg.existing == ExistingOverwrite:
		if err = x.remove(path); err == nil {
			err = x.mkdir(path)
		}
	default:
		return x.existing(e)
	}
	if err != nil {
		return err
	}
	// A directory that was there before keeps its mode and times, unless
	// existing things are to be replaced.
	if x.made[path] || x.cfg.existing == ExistingOverwrite {
		x.dirs[path] = dirMeta{mode: e.Mode, hasMode: e.HasMode, modified: e.Modified, accessed: e.Accessed}
	}
	x.result.Extracted++
	return nil
}

// permissions returns the mode to apply to what has the stored mode.
func (x *extractor) permissions(mode fs.FileMode) fs.FileMode {
	keep := fs.ModePerm
	if x.cfg.specialBits {
		keep |= fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
	}
	return mode & keep
}

func (x *extractor) applyModes(hasMode bool) bool {
	return hasMode && !x.cfg.noPerm && runtime.GOOS != "windows"
}

// finishDirs applies modes and times to the directories, the deepest first, so
// that a read-only one does not block what it holds.
func (x *extractor) finishDirs(ctx context.Context) error {
	paths := make([]string, 0, len(x.dirs))
	for p := range x.dirs {
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A later entry may have replaced the directory or one above it, and
		// nothing is applied through a link.
		if !x.stillDirectory(p) {
			continue
		}
		m := x.dirs[p]
		if !x.cfg.noTimes && !m.modified.IsZero() {
			if err := os.Chtimes(p, m.accessed, m.modified); err != nil {
				return err
			}
		}
		if x.applyModes(m.hasMode) {
			if err := os.Chmod(p, x.permissions(m.mode)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x *extractor) stillDirectory(p string) bool {
	stop := x.top
	if _, ok := x.inside(p); !ok {
		stop = filepath.VolumeName(p) + string(filepath.Separator)
	}
	for ; p != stop && p != filepath.Dir(p); p = filepath.Dir(p) {
		if info, err := x.lstat(p); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// safeTarget reports whether a link in dir may have this target: relative, with
// ".." only in front and not climbing out of the target directory, and leading
// to a place inside it through whatever is on disk.
func (x *extractor) safeTarget(dir, target string) bool {
	if target == "" || target[0] == '/' || target[0] == '\\' || len(target) >= 2 && isDrive(target[:2]) {
		return false
	}
	rel, ok := x.inside(dir)
	if !ok {
		return false
	}
	depth := 0
	if rel != "." {
		depth = strings.Count(rel, string(filepath.Separator)) + 1
	}
	named := false
	for c := range strings.SplitSeq(strings.ReplaceAll(target, `\`, "/"), "/") {
		switch c {
		case "", ".":
		case "..":
			if depth--; named || depth < 0 {
				return false
			}
		default:
			// Windows drops trailing dots and spaces and knows device names, so
			// such a target may not lead where its name says.
			if runtime.GOOS == "windows" && !windowsName(c) {
				return false
			}
			named = true
		}
	}
	// A link that was on disk before may lead anywhere.
	p, err := x.follow(dir, strings.Split(filepath.ToSlash(target), "/"))
	if err != nil {
		return false
	}
	_, ok = x.inside(p)
	return ok
}

func (x *extractor) symlink(e *Entry, parent, path string) error {
	target := e.Linkname
	if strings.IndexByte(target, 0) >= 0 {
		return x.refuse(e, RuleInvalidName)
	}
	if target == "" || x.cfg.symlinks != LinkUnsafe && !x.safeTarget(parent, target) {
		return x.refuse(e, RuleLinkEscape)
	}
	if ok, err := x.clear(e, path); !ok || err != nil {
		return err
	}
	if err := os.Symlink(filepath.FromSlash(target), path); err != nil {
		return err
	}
	x.result.Extracted++
	return nil
}

// linkSource finds the file that a hard link names, among those written.
func (x *extractor) linkSource(e *Entry) (written, bool) {
	c := *x.cfg
	c.sanitize = false // a link target is never rewritten
	names, rule := (&extractor{cfg: &c}).components(e, e.Linkname)
	if rule != "" || len(names) == 0 {
		return written{}, false
	}
	w, ok := x.files[strings.Join(names, "/")]
	// It must still be the file that was written, not reached through a link.
	if !ok || !x.stillDirectory(filepath.Dir(w.path)) {
		return written{}, false
	}
	info, err := x.lstat(w.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, w.info) {
		return written{}, false
	}
	return w, true
}

func (x *extractor) hardLink(e *Entry, names []string, source written, path string) error {
	if x.cfg.existing == ExistingOverwrite {
		if info, err := x.lstat(path); err == nil && os.SameFile(info, source.info) {
			x.record(names, path, info) // it is the link already
			x.result.Extracted++
			return nil
		}
	}
	if ok, err := x.clear(e, path); !ok || err != nil {
		return err
	}
	// Some file systems have no hard links: the content is copied, as it is for
	// an entry that stands for a copy.
	if e.copied || os.Link(source.path, path) != nil {
		if err := x.copyFile(e, source, path); err != nil {
			return err
		}
	}
	info, err := x.lstat(path)
	if err != nil {
		return err
	}
	x.record(names, path, info)
	x.result.Extracted++
	return nil
}

func (x *extractor) record(names []string, path string, info fs.FileInfo) {
	if x.files != nil {
		x.files[strings.Join(names, "/")] = written{path, info}
	}
}

// copyFile stands in for a hard link. The copies count against MaxTotalSize.
func (x *extractor) copyFile(e *Entry, source written, path string) error {
	limit := totalLimit(x.cfg.limits)
	if source.info.Size() > limit-x.result.Bytes {
		return &LimitError{Format: x.format, Entry: e.Name, Limit: "MaxTotalSize", Max: limit, Value: x.result.Bytes + source.info.Size()}
	}
	var in *os.File
	var err error
	if rel, ok := x.inside(source.path); ok {
		in, err = x.root.Open(rel)
	} else {
		in, err = os.Open(source.path)
	}
	if err != nil {
		return err
	}
	defer in.Close()
	return x.write(path, source.info.Mode(), true, in, nil, source.info.Size(), source.info.ModTime(), time.Time{}, nil)
}

func (x *extractor) file(e *Entry, names []string, path string) error {
	// The content is opened first, so that an entry that cannot be read leaves
	// what is there alone.
	rc, err := e.OpenContext(x.ctx)
	if err != nil {
		if x.damage(e, err) {
			return x.unreadable(e, err)
		}
		return err
	}
	defer func() { rc.Close() }()
	// Unless damaged files are kept, a file that is to be replaced must stay if
	// the entry turns out damaged, so the entry is read through first. A stream cannot be
	// read twice.
	if x.cfg.recovery && x.cfg.damaged != DamagedKeep && x.cfg.existing == ExistingOverwrite && x.a.RandomAccess() {
		if _, err := x.lstat(path); err == nil {
			if _, err := io.Copy(io.Discard, rc); err != nil {
				if x.damage(e, err) {
					return x.unreadable(e, err)
				}
				return err
			}
			again, err := e.OpenContext(x.ctx)
			if err != nil {
				return err
			}
			rc.Close()
			rc = again
		}
	}
	if ok, err := x.clear(e, path); !ok || err != nil {
		return err
	}
	var regions []region
	if e.sparse {
		regions = append([]region{}, e.data...)
	}
	// Under DamagedKeep the file ends where its content could be read to.
	keep := func(err error) bool {
		if x.cfg.damaged != DamagedKeep || !x.damage(e, err) {
			return false
		}
		if !e.Damaged { // else counted already
			x.countDamaged(e)
		}
		return true
	}
	before := x.result.Bytes
	if err := x.write(path, e.Mode, e.HasMode, rc, regions, e.Size, e.Modified, e.Accessed, keep); err != nil {
		if x.damage(e, err) {
			x.result.Bytes = before // nothing of the file stays
			return x.unreadable(e, err)
		}
		return err
	}
	if x.files != nil {
		info, err := x.lstat(path)
		if err != nil {
			return err
		}
		x.record(names, path, info)
	}
	x.result.Extracted++
	return nil
}

// countDamaged counts a damaged file, once.
func (x *extractor) countDamaged(e *Entry) {
	e.Damaged = true
	if x.result.Damaged++; len(x.result.DamagedNames) < 1000 {
		x.result.DamagedNames = append(x.result.DamagedNames, e.Name)
	}
}

func isDamage(err error) bool {
	return errors.Is(err, ErrFormat) || errors.Is(err, ErrChecksum)
}

// damage reports whether err is damage that recovery gets past: wrong or
// missing data in an archive of a format that is recovered. Of an encrypted
// entry only a cut counts, since anything else may be a wrong password, which
// gives noise and not content.
func (x *extractor) damage(e *Entry, err error) bool {
	if !x.cfg.recovery || x.a.format != FormatZip && x.a.format != FormatCFB || !isDamage(err) {
		return false
	}
	var flags uint16
	switch h := e.sys.(type) {
	case *zip.Entry:
		flags = h.Flags
	case *zip.Header:
		flags = h.Flags
	}
	return flags&zip.FlagEncrypted == 0 || errors.Is(err, io.ErrUnexpectedEOF)
}

// unreadable applies the policy to a damaged file of which nothing is written.
func (x *extractor) unreadable(e *Entry, err error) error {
	if !e.Damaged {
		x.countDamaged(e)
	}
	if x.cfg.damaged == DamagedFail {
		return &FormatError{Format: x.format, Entry: e.Name, Offset: -1, Expected: "an undamaged entry", Err: err}
	}
	x.result.Skipped++
	return nil
}

// write creates the file at path with the content of r. If it cannot be written
// completely it is removed, unless keep accepts the error that ends its content.
func (x *extractor) write(path string, mode fs.FileMode, hasMode bool, r io.Reader, regions []region, size int64, modified, accessed time.Time, keep func(error) bool) (err error) {
	perm := fs.FileMode(0o666)
	if x.applyModes(hasMode) {
		perm = 0o600 // until the content is in
	}
	f, err := x.create(path, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			x.remove(path)
		}
	}()
	if err := x.copy(f, r, regions, size, keep); err != nil {
		return err
	}
	// Writing clears setuid and setgid, so the mode comes after.
	if x.applyModes(hasMode) {
		if err := f.Chmod(x.permissions(mode)); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !x.cfg.noTimes && !modified.IsZero() {
		return os.Chtimes(path, accessed, modified)
	}
	return nil
}

// copy copies r to f. For a sparse file only the data regions are written, so
// that the holes stay holes.
func (x *extractor) copy(f *os.File, r io.Reader, regions []region, size int64, keep func(error) bool) error {
	if x.buf == nil {
		x.buf = make([]byte, 64<<10)
	}
	var pos int64
	for {
		n, rerr := r.Read(x.buf)
		// The read may be what saw the cancellation.
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if n > 0 {
			if regions == nil {
				if _, err := f.Write(x.buf[:n]); err != nil {
					return err
				}
			}
			for len(regions) > 0 {
				g := regions[0]
				from, to := max(g.offset, pos), min(g.offset+g.length, pos+int64(n))
				if from < to {
					if _, err := f.WriteAt(x.buf[from-pos:to-pos], from); err != nil {
						return err
					}
				}
				if g.offset+g.length > pos+int64(n) {
					break
				}
				regions = regions[1:]
			}
			pos += int64(n)
			x.result.Bytes += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if keep != nil && keep(rerr) {
				return nil
			}
			return rerr
		}
	}
	if size >= 0 && pos != size {
		err := &FormatError{Format: x.format, Offset: -1, Expected: "content of the declared size", Err: io.ErrUnexpectedEOF}
		if keep == nil || !keep(err) {
			return err
		}
	}
	if regions != nil {
		return f.Truncate(pos) // the file may end in a hole
	}
	return nil
}
