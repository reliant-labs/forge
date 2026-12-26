//go:build !windows

package atomicfile

import (
	"io/fs"
	"os"
)

// createPrivate creates name: the mode bits make it private.
func createPrivate(name string, perm fs.FileMode) (f *os.File, unprotected, err error) {
	f, err = os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
	return f, nil, err
}

// keepRights has nothing to do: WriteFunc copies an existing file's mode.
func keepRights(string, string) error { return nil }
