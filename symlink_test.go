package onearchive

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// needSymlinks skips a test that creates symbolic links where the account may
// not: Windows refuses with ERROR_PRIVILEGE_NOT_HELD unless the process holds
// the right or Developer Mode is on. Any other failure fails the test.
func needSymlinks(t *testing.T) {
	t.Helper()
	err := os.Symlink("target", filepath.Join(t.TempDir(), "link"))
	const privilegeNotHeld = syscall.Errno(1314)
	switch {
	case err == nil:
	case runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld):
		t.Skip("may not create symbolic links:", err)
	default:
		t.Fatal(err)
	}
}
