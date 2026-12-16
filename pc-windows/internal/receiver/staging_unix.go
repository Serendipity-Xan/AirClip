//go:build unix

package receiver

import (
	"os"

	"golang.org/x/sys/unix"
)

const errRunBusy = unix.EWOULDBLOCK

func lockRun(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
