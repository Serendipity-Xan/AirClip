//go:build windows

package clipboard

import (
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15

	gmemMoveable = 0x0002
	gmemZeroInit = 0x0040

	openClipboardMaxRetries = 10
	openClipboardRetryDelay = 30 * time.Millisecond
	maxClipboardReadBytes   = 128 * 1024 * 1024 // 128 MiB guard for raw clipboard reads
)

var (
	user32                         = windows.NewLazySystemDLL("user32.dll")
	kernel32                       = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
	procRtlMoveMemory              = kernel32.NewProc("RtlMoveMemory")
)

// ContentKind identifies the type of content currently stored in the Windows clipboard.
type ContentKind string

const (
	ContentEmpty ContentKind = ""
	ContentText  ContentKind = "text"
	ContentImage ContentKind = "image"
	ContentFiles ContentKind = "files"
)

// Content holds a typed snapshot read from the Windows clipboard.
type Content struct {
	Kind     ContentKind
	Text     string
	PNGBytes []byte
	Files    []string
	Hash     string
}

// Writer abstracts clipboard writes so receiver/aggregator can be unit-tested cleanly.
type Writer interface {
	WriteText(text string) error
	WriteImageDIB(imgBytes []byte) error
	WriteFiles(paths []string) error
}

// Reader abstracts clipboard reads.
type Reader interface {
	Read() (Content, error)
}

// WinClipboard writes to the native Windows clipboard using pure Win32 syscalls (zero CGO).
type WinClipboard struct {
	mu sync.Mutex
}

// NewWinClipboard creates a WinClipboard instance.
func NewWinClipboard() *WinClipboard {
	return &WinClipboard{}
}

// WriteText writes UTF-8 text to the Windows clipboard as CF_UNICODETEXT.
func (w *WinClipboard) WriteText(text string) error {
	data := EncodeUTF16LE(text)
	return w.setClipboardBytes(cfUnicodeText, data)
}

// WriteImageDIB decodes PNG/JPEG/BMP/WebP image bytes and writes them as 32-bit bottom-up CF_DIB.
func (w *WinClipboard) WriteImageDIB(imgBytes []byte) error {
	dib, err := EncodeDIB(imgBytes)
	if err != nil {
		return err
	}
	return w.setClipboardBytes(cfDIB, dib)
}

// WriteFiles writes one or more file paths to the Windows clipboard as CF_HDROP.
func (w *WinClipboard) WriteFiles(paths []string) error {
	drop, err := EncodeDropFiles(paths)
	if err != nil {
		return err
	}
	return w.setClipboardBytes(cfHDrop, drop)
}

// Read inspects the native Windows clipboard in priority order:
// CF_HDROP (files) -> CF_DIB (image converted to lossless PNG) -> CF_UNICODETEXT (UTF-8 string).
func (w *WinClipboard) Read() (Content, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(); err != nil {
		return Content{}, err
	}
	defer procCloseClipboard.Call()

	// 1. CF_HDROP (files copied in Explorer)
	if isFormatAvailable(cfHDrop) {
		raw, err := readClipboardBytes(cfHDrop)
		if err == nil && len(raw) > 0 {
			paths, err := DecodeDropFiles(raw)
			if err == nil && len(paths) > 0 {
				return Content{
					Kind:  ContentFiles,
					Files: paths,
					Hash:  HashFiles(paths),
				}, nil
			}
		}
	}

	// 2. CF_DIB (bitmap image / screenshot -> lossless PNG)
	if isFormatAvailable(cfDIB) {
		raw, err := readClipboardBytes(cfDIB)
		if err == nil && len(raw) > 0 {
			pngBytes, hash, err := DecodeDIBToPNGWithHash(raw)
			if err == nil && len(pngBytes) > 0 {
				return Content{
					Kind:     ContentImage,
					PNGBytes: pngBytes,
					Hash:     hash,
				}, nil
			}
		}
	}

	// 3. CF_UNICODETEXT (UTF-16LE string)
	if isFormatAvailable(cfUnicodeText) {
		raw, err := readClipboardBytes(cfUnicodeText)
		if err == nil && len(raw) > 0 {
			text := DecodeUTF16LE(raw)
			if text != "" {
				return Content{
					Kind: ContentText,
					Text: text,
					Hash: HashText(text),
				}, nil
			}
		}
	}

	return Content{Kind: ContentEmpty}, nil
}

func isFormatAvailable(format uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(format)
	return r != 0
}

func readClipboardBytes(format uintptr) ([]byte, error) {
	hMem, _, err := procGetClipboardData.Call(format)
	if hMem == 0 {
		return nil, fmt.Errorf("GetClipboardData(format=%d) failed: %w", format, err)
	}
	size, _, _ := procGlobalSize.Call(hMem)
	if size == 0 {
		return nil, nil
	}
	if size > maxClipboardReadBytes {
		return nil, fmt.Errorf("clipboard format %d size %d exceeds limit", format, size)
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return nil, fmt.Errorf("GlobalLock failed: %w", err)
	}
	defer procGlobalUnlock.Call(hMem)

	buf := make([]byte, size)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, size)
	return buf, nil
}

func (w *WinClipboard) setClipboardBytes(format uintptr, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Windows requires OpenClipboard and CloseClipboard to execute on the same OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()

	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("EmptyClipboard failed: %w", err)
	}

	hMem, _, err := procGlobalAlloc.Call(uintptr(gmemMoveable|gmemZeroInit), uintptr(len(data)))
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc(%d) failed: %w", len(data), err)
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("GlobalLock failed: %w", err)
	}

	if len(data) > 0 {
		procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	}
	procGlobalUnlock.Call(hMem)

	r, _, err := procSetClipboardData.Call(format, hMem)
	if r == 0 {
		// System only takes ownership when SetClipboardData succeeds.
		procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData(format=%d) failed: %w", format, err)
	}
	return nil
}

// openClipboardWithRetry retries OpenClipboard up to 10 times (30ms apart) to avoid lock races
// with clipboard managers such as DeskBox.
func openClipboardWithRetry() error {
	var lastErr error
	for i := 0; i < openClipboardMaxRetries; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		lastErr = err
		if i < openClipboardMaxRetries-1 {
			time.Sleep(openClipboardRetryDelay)
		}
	}
	return fmt.Errorf("OpenClipboard failed after %d retries: %w", openClipboardMaxRetries, lastErr)
}
