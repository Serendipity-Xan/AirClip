//go:build windows

package tray

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

type shellProcessIdentity struct {
	image   string
	userSID string
	session uint32
}

func trustedShellPID(class string, foregroundPID, shellPID uint32) bool {
	return checkShellPID(class, foregroundPID, shellPID, windows.GetSystemWindowsDirectory, readShellProcess)
}

func checkShellPID(class string, foregroundPID, shellPID uint32, systemDir func() (string, error), lookup func(uint32) (shellProcessIdentity, bool)) bool {
	if foregroundPID == 0 || shellPID == 0 || foregroundPID == shellPID {
		return shellIdentityMatches(class, foregroundPID, shellPID)
	}
	// Only folder windows can belong to a separate Explorer process.
	if class != "CabinetWClass" && class != "ExploreWClass" {
		return false
	}
	dir, err := systemDir()
	if err != nil || !filepath.IsAbs(dir) || len(filepath.VolumeName(dir)) != 2 {
		return false
	}
	expected := filepath.Join(dir, "explorer.exe")
	// Compare the full paths returned by the kernel. Never resolve, stat or
	// normalize a candidate path supplied by an unrelated foreground process.
	matches := func(p shellProcessIdentity) bool {
		return p.userSID != "" && p.session != 0 && len(p.image) == len(expected) && strings.EqualFold(p.image, expected)
	}
	shell, ok := lookup(shellPID)
	if !ok || !matches(shell) {
		return false
	}
	fg, ok := lookup(foregroundPID)
	return ok && matches(fg) && fg.userSID == shell.userSID && fg.session == shell.session
}

// Called from the shortcut hook. Query only local process and token metadata,
// without account-name resolution, COM or caching trust across PID reuse.
func readShellProcess(pid uint32) (shellProcessIdentity, bool) {
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return shellProcessIdentity{}, false
	}
	defer windows.CloseHandle(proc)
	var image [windows.MAX_PATH]uint16
	n := uint32(len(image))
	if windows.QueryFullProcessImageName(proc, 0, &image[0], &n) != nil || n == 0 || n >= uint32(len(image)) {
		return shellProcessIdentity{}, false
	}
	var session uint32
	if windows.ProcessIdToSessionId(pid, &session) != nil {
		return shellProcessIdentity{}, false
	}
	var token windows.Token
	if windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token) != nil {
		return shellProcessIdentity{}, false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user.User.Sid == nil {
		return shellProcessIdentity{}, false
	}
	return shellProcessIdentity{
		image:   windows.UTF16ToString(image[:n]),
		userSID: user.User.Sid.String(),
		session: session,
	}, true
}
