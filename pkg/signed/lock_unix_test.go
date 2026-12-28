//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package signed

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileMarks_APipe(t *testing.T) {
	noFile(t, func(path string) error { return syscall.Mkfifo(path, 0o600) })
}

// What cannot be removed does not keep the marks from being forgotten.
func TestForget_AnUnfinishedFileThatStays(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("nothing stops this user")
	}
	f := newMarks(t)
	putMark(t, f, markAt(1))
	closed := filepath.Join(f.dir, unfinished+"x")
	require.NoError(t, os.MkdirAll(filepath.Join(closed, "more"), 0o700))
	require.NoError(t, os.Chmod(closed, 0o500))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	n, err := f.Forget(t.Context(), testPlace.Issuer)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
