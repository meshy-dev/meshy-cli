//go:build windows

package auth

import (
	"os"
	"syscall"
)

// openShared opens a file for reading that another process may replace by
// renaming over it while it is open (replaceFile). os.Open leaves out
// FILE_SHARE_DELETE, and while any handle lacks it the replacing rename fails
// on Windows: a writer that has just rotated a refresh token would then lose
// it. Node, which the 0.x releases run on, opens with FILE_SHARE_DELETE too.
func openShared(name string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}
