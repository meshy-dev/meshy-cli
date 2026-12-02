//go:build !windows

package notifier

import (
	"os"
	"syscall"
)

func prepareParent() {}

// childDetached reports whether this process leads a session of its own,
// out of reach of the signals of the terminal its parent ran at.
func childDetached() bool {
	sid, err := syscall.Getsid(0)
	return err == nil && sid == os.Getpid()
}
