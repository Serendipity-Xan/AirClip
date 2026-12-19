//go:build windows

package tray

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	sendAppKey      = `Software\Classes\AppUserModelId\` + sendAUMID
	sendURLKey      = `Software\Classes\` + sendScheme
	sendOpenKey     = sendURLKey + `\shell\open\command`
	assocCommand    = 1
	assocExecutable = 2
)

// Read-only installer contract. AirClipExecutable is our own REG_SZ ownership
// marker, not a Windows activation mechanism. Check both HKCU and the effective
// default handler (including UserChoice) on each post, never at package init.
func sendRegistered() bool {
	exe, err := os.Executable()
	return err == nil && sendRegistrationMatches(exe, sendRegEquals, sendAssociation)
}

func sendRegistrationMatches(exe string, equals func(key, name, value string) bool, assoc func(uintptr) string) bool {
	if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\"%\x00") {
		return false
	}
	command := `"` + exe + `" --airclip-notice "%1"`
	return equals(sendAppKey, "DisplayName", "AirClip") &&
		equals(sendAppKey, "AirClipExecutable", exe) &&
		equals(sendURLKey, "URL Protocol", "") &&
		equals(sendOpenKey, "", command) &&
		assoc(assocCommand) == command && assoc(assocExecutable) == exe
}

func sendRegEquals(path, name, want string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	if path == sendOpenKey {
		if _, _, err := k.GetValue("DelegateExecute", nil); err != registry.ErrNotExist {
			return false
		}
	}
	// Compare the entire REG_SZ including its terminator. GetStringValue alone
	// would accept a prefix before an embedded NUL or an expandable string.
	w, err := windows.UTF16FromString(want)
	if err != nil {
		return false
	}
	buf := make([]byte, 2*len(w))
	n, typ, err := k.GetValue(name, buf)
	if err != nil || typ != registry.SZ || n != len(buf) {
		return false
	}
	for i, c := range w {
		if uint16(buf[2*i])|uint16(buf[2*i+1])<<8 != c {
			return false
		}
	}
	return true
}

var assocQueryStringW = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

func sendAssociation(kind uintptr) string {
	if assocQueryStringW.Find() != nil {
		return ""
	}
	const assocIsProtocol = 0x1000
	scheme, _ := windows.UTF16PtrFromString(sendScheme)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	hr, _, _ := assocQueryStringW.Call(assocIsProtocol, kind, uintptr(unsafe.Pointer(scheme)), 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if hr != 0 || n == 0 || n > uint32(len(buf)) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}
