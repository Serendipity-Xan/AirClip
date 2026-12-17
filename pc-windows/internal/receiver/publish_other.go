//go:build !windows && !darwin

package receiver

import "os"

// Hard-linking a completed file atomically fails if the target already exists.
func moveNoReplace(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	_ = os.Remove(from)
	return nil
}
