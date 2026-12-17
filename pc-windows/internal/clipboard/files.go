package clipboard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ApproveFiles binds a remote request to the whole selection of readable regular
// files. Keep the opened handle's identity (Lstat can be lazy on Windows) so
// the sender can reject a replacement after discovery or before reopening.
func ApproveFiles(paths []string) ([]os.FileInfo, error) {
	if len(paths) == 0 {
		return nil, errors.New("剪贴板没有文件")
	}
	unreadable := func(err error) error {
		if errors.Is(err, os.ErrPermission) {
			return errors.New("系统拒绝读取所选文件，请检查文件访问权限，整批未发送")
		}
		return errors.New("有文件不可读，整批未发送")
	}
	approved := make([]os.FileInfo, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) || strings.Contains(filepath.ToSlash(path)+"/", "/../") {
			return nil, errors.New("文件路径无效，整批未发送")
		}
		entry, err := os.Lstat(path)
		if err != nil {
			return nil, unreadable(err)
		}
		if !entry.Mode().IsRegular() {
			return nil, errors.New("暂不支持文件夹或链接，整批未发送")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, unreadable(err)
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			return nil, unreadable(err)
		}
		if !info.Mode().IsRegular() || !os.SameFile(entry, info) {
			return nil, errors.New("文件已更改，整批未发送")
		}
		approved = append(approved, info)
	}
	return approved, nil
}
