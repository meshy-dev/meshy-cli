//go:build !windows

package operations

import (
	"errors"
	"syscall"
)

// processAlive reports whether a process with this pid exists. A process
// owned by another user still exists.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
