package receiver

import "golang.org/x/sys/windows"

// COPY_ALLOWED supports a different destination volume. Omitting
// REPLACE_EXISTING keeps Windows from clobbering a namesake.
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
