//go:build !windows

package lan

// Device evidence is currently available only from Windows.
func IsUSBPeer(string) bool { return false }
