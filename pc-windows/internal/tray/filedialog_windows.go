//go:build windows

package tray

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	ofnNoChangeDir      = 0x00000008
	ofnAllowMultiSelect = 0x00000200
	ofnPathMustExist    = 0x00000800
	ofnFileMustExist    = 0x00001000
	ofnExplorer         = 0x00080000

	mbOK              = 0x00000000
	mbIconError       = 0x00000010
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000
)

var (
	modComdlg32          = windows.NewLazySystemDLL("comdlg32.dll")
	procGetOpenFileNameW = modComdlg32.NewProc("GetOpenFileNameW")
	procCommDlgExtended  = modComdlg32.NewProc("CommDlgExtendedError")
	procMessageBoxW      = modUser32.NewProc("MessageBoxW")
)

// openFileNameW matches Win32 OPENFILENAMEW (sizeof = 152 on windows/amd64).
type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// PickFiles opens the native Windows multi-file picker dialog (GetOpenFileNameW) and returns selected file paths.
// Returns (nil, nil) if the user cancelled the dialog.
func PickFiles(owner uintptr, title string) ([]string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if strings.TrimSpace(title) == "" {
		title = "选择要发送的文件"
	}
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return nil, err
	}

	// Double-null-terminated Win32 filter pairs: "Label\0Pattern\0...\0\0"
	filterUTF16 := encodeFilterPairs(
		"所有文件 (*.*)", "*.*",
		"图片与视频", "*.png;*.jpg;*.jpeg;*.webp;*.gif;*.bmp;*.mp4;*.mov;*.mkv;*.webm",
	)

	// 65536 UTF-16 code units (~128 KiB) supports selecting many files at once.
	fileBuf := make([]uint16, 65536)

	ofn := openFileNameW{
		lStructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner: owner,
		lpstrFilter: &filterUTF16[0],
		nFilterIndex: 1,
		lpstrFile:   &fileBuf[0],
		nMaxFile:    uint32(len(fileBuf)),
		lpstrTitle:  titlePtr,
		flags:       ofnAllowMultiSelect | ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}

	ret, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		code, _, _ := procCommDlgExtended.Call()
		if code == 0 {
			// User cancelled.
			return nil, nil
		}
		return nil, fmt.Errorf("GetOpenFileNameW failed (CommDlgExtendedError=0x%x)", code)
	}
	return ParseOpenFileNames(fileBuf), nil
}

// ParseOpenFileNames parses the double-null-terminated UTF-16 buffer returned by GetOpenFileNameW
// with OFN_ALLOWMULTISELECT | OFN_EXPLORER.
func ParseOpenFileNames(buf []uint16) []string {
	var parts []string
	start := 0
	for i, ch := range buf {
		if ch == 0 {
			if i == start {
				break
			}
			parts = append(parts, string(utf16.Decode(buf[start:i])))
			start = i + 1
		}
	}
	if len(parts) == 0 {
		return nil
	}
	if len(parts) == 1 {
		return []string{parts[0]}
	}
	dir := parts[0]
	out := make([]string, 0, len(parts)-1)
	for _, name := range parts[1:] {
		if strings.TrimSpace(name) == "" {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	return out
}

func encodeFilterPairs(pairs ...string) []uint16 {
	var out []uint16
	for _, s := range pairs {
		out = append(out, utf16.Encode([]rune(s))...)
		out = append(out, 0)
	}
	out = append(out, 0)
	return out
}

// ShowMessageBox displays a native Windows message box (useful for GUI-subsystem CLI modes like --send).
func ShowMessageBox(title, body string, isError bool) {
	tPtr, _ := windows.UTF16PtrFromString(title)
	bPtr, _ := windows.UTF16PtrFromString(body)
	flags := uintptr(mbOK | mbSetForeground)
	if isError {
		flags |= mbIconError
	} else {
		flags |= mbIconInformation
	}
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(bPtr)), uintptr(unsafe.Pointer(tPtr)), flags)
}
