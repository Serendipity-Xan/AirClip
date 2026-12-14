//go:build windows

package sendto

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const shortcutFilename = "AirClip.lnk"

// ShortcutPath returns %APPDATA%\Microsoft\Windows\SendTo\AirClip.lnk.
func ShortcutPath() (string, error) {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("resolve APPDATA dir: %w", err)
		}
		appData = base
	}
	return filepath.Join(appData, "Microsoft", "Windows", "SendTo", shortcutFilename), nil
}

// IsEnabled reports whether the Explorer "Send to -> AirClip" shortcut exists.
func IsEnabled() (bool, error) {
	p, err := ShortcutPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// SetEnabled creates or removes %APPDATA%\Microsoft\Windows\SendTo\AirClip.lnk pointing to AirClip.exe --send.
func SetEnabled(enabled bool) error {
	lnkPath, err := ShortcutPath()
	if err != nil {
		return err
	}
	if !enabled {
		if err := os.Remove(lnkPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove SendTo shortcut: %w", err)
		}
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	return CreateShortcut(lnkPath, exePath)
}

// CreateShortcut writes a Windows .lnk shortcut at lnkPath targeting exePath with "--send" arguments.
func CreateShortcut(lnkPath, exePath string) error {
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return fmt.Errorf("create SendTo dir: %w", err)
	}

	const psScript = `
$ws = New-Object -ComObject WScript.Shell
$sc = $ws.CreateShortcut($env:AIRCLIP_LNK_PATH)
$sc.TargetPath = $env:AIRCLIP_EXE_PATH
$sc.Arguments = '--send'
$sc.WorkingDirectory = $env:AIRCLIP_WORKDIR
$sc.IconLocation = "$env:AIRCLIP_EXE_PATH,0"
$sc.Description = '使用 AirClip 发送文件到默认目标设备'
$sc.Save()
`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", psScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(),
		"AIRCLIP_LNK_PATH="+lnkPath,
		"AIRCLIP_EXE_PATH="+exePath,
		"AIRCLIP_WORKDIR="+filepath.Dir(exePath),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("create SendTo shortcut: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
