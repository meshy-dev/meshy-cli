//go:build windows

package slicer

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// detachAttr starts the slicer without the CLI's console and in a process
// group of its own, the flags of Node's detached spawn, so closing the
// console or a Ctrl-C there does not reach it.
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}

// canExecute has nothing to check: Windows files carry no execute
// permission, and Node's X_OK test there only checks that the file exists.
func canExecute(string) error { return nil }

// isMissingPath is a stat error that, besides fs.ErrNotExist, 0.8.8
// reported as a missing file: Node turns these Windows errors into ENOENT
// or ENOTDIR (a path through a regular file, a name Windows refuses).
func isMissingPath(err error) bool {
	return errors.Is(err, windows.ERROR_DIRECTORY) || errors.Is(err, windows.ERROR_INVALID_NAME)
}
