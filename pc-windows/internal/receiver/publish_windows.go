package receiver

import (
	"golang.org/x/sys/windows"
	"path/filepath"
)

// PublishPullFile atomically reserves a collision-free name for a fully
// validated temporary file already in the destination directory.
func PublishPullFile(tmp, name string) (string, error) {
	return moveUnique(tmp, filepath.Dir(tmp), SanitizeFilename(name))
}

// Omitting REPLACE_EXISTING keeps Windows from clobbering a namesake.
func moveNoReplace(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_COPY_ALLOWED)
}
