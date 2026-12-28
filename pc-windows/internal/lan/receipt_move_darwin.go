package lan

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The staged record is already synced. Only confirmation may replace an
// existing claim; batch admission and cancellation must create a new record.
func moveReceipt(from, to string, replace bool) error {
	if replace {
		if err := os.Rename(from, to); err != nil {
			return err
		}
	} else if err := unix.RenamexNp(from, to, unix.RENAME_EXCL); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
