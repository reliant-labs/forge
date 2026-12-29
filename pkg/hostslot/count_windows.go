//go:build windows

package hostslot

import (
	"os"
	"path/filepath"
)

// os.Rename and os.ReadFile get in each other's way on Windows: the replace is
// refused while a reader has the file open, and hides the file from readers
// for an instant. The methods of os.Root do not: its Rename asks for POSIX
// semantics (the new file takes the name in one step, and a reader keeps the
// old one), and its reads let the file be replaced under them. Both sides are
// needed.

// readCountFile reads path without holding up a replace of it.
func readCountFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Base(path))
}

// replaceCountFile renames tmp over path, a file of the same directory.
func replaceCountFile(tmp, path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(filepath.Base(tmp), filepath.Base(path))
}
