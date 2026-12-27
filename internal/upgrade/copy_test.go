package upgrade

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// refusing is an object store whose upload fails after its first bytes.
type refusing struct{ Objects }

func (refusing) Put(_ context.Context, _ string, r io.Reader, _ int64) error {
	_, _ = io.ReadFull(r, make([]byte, 100))
	return errors.New("the store is gone")
}

func TestBackup_LargeCopy_EachFaultIsNamed(t *testing.T) {
	// As the client of rqlite does, a failed write is answered with an error of its own.
	send := func(broken bool) func(context.Context, io.Writer) (int64, error) {
		return func(_ context.Context, to io.Writer) (int64, error) {
			for range 64 {
				if _, err := to.Write(make([]byte, 32<<10)); err != nil {
					return 0, errors.New("the copy of the database broke off")
				}
			}
			if broken {
				return 0, errors.New("the copy of the database broke off")
			}
			return 2 << 20, nil
		}
	}
	w := newWorld(t, "0.4.0", "0.5.0")
	w.Database = send(false)
	w.Objects = func(context.Context) (Objects, error) { return refusing{w.objects}, nil }
	require.Error(t, w.run(t, "backup"))
	require.Contains(t, w.alerts()[0], `"object_store"`)

	w = newWorld(t, "0.4.0", "0.5.0")
	w.Database = send(true)
	require.Error(t, w.run(t, "backup"))
	require.Contains(t, w.alerts()[0], `"database"`)
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestBackup_FullDisk_SaysSoWithTheSize(t *testing.T) {
	was := spool
	t.Cleanup(func() { spool = was })
	spool = func(*os.File) io.Writer { return full{} }
	w := newWorld(t, "0.4.0", "0.5.0")
	err := w.run(t, "backup")
	require.ErrorContains(t, err, "is full")
	require.ErrorContains(t, err, "needs 16384 bytes")
	require.Contains(t, w.alerts()[0], `"disk"`)
}

func TestAnyStep_RemovesCopiesNoLivingJobHolds(t *testing.T) {
	dir := t.TempDir()
	w := newWorld(t, "0.4.0", "0.5.0")
	t.Setenv("TMPDIR", dir)
	left, held, other := filepath.Join(dir, "odin-backup-1.sqlite"), filepath.Join(dir, "odin-backup-2.sqlite"),
		filepath.Join(dir, "other.sqlite")
	for _, name := range []string{left, held, other} {
		require.NoError(t, os.WriteFile(name, []byte("x"), 0o600))
	}
	f, err := os.Open(held)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
	require.NoError(t, w.run(t, "check"))
	require.NoFileExists(t, left)
	require.FileExists(t, held)
	require.FileExists(t, other)
}
