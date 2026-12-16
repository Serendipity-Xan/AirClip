package receiver

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
)

// Move only complete files. MoveFileEx with COPY_ALLOWED supports a different
// destination volume and without REPLACE_EXISTING never clobbers a namesake.
func (a *Aggregator) publish(item *receivedItem) error {
	if item.path == "" || a.getConfig == nil {
		return nil
	}
	dir := a.getConfig().ReceiveDir
	if dir == "" {
		return nil
	}
	return publishInDir(item, dir)
}

func publishInDir(item *receivedItem, dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	src, err := windows.UTF16PtrFromString(item.path)
	if err != nil {
		return err
	}
	name := SanitizeFilename(item.meta.Filename)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 10000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		path := filepath.Join(dir, n)
		dst, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		err = windows.MoveFileEx(src, dst, windows.MOVEFILE_COPY_ALLOWED)
		if err == windows.ERROR_ALREADY_EXISTS || err == windows.ERROR_FILE_EXISTS {
			continue
		}
		if err != nil {
			return err
		}
		item.path = path
		return nil
	}
	return fmt.Errorf("同名文件太多: %s", name)
}
