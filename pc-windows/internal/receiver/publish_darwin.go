package receiver

import "golang.org/x/sys/unix"

// Plain os.Rename on macOS would replace an existing destination.
func moveNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}
