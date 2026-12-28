//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package signed

import (
	"errors"
	"os"
)

const canLock = false

func tryLock(*os.File) (bool, error) { return false, errors.ErrUnsupported }

func unlock(*os.File) {}
