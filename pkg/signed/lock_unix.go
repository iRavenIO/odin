//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package signed

import (
	"errors"
	"os"
	"syscall"
)

const canLock = true

// tryLock says whether the file is locked now. Each opening of a file has a lock of its own, also in one program.
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return false, nil
	}
	return err == nil, err
}

func unlock(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
