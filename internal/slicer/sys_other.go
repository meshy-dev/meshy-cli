//go:build !unix && !windows

package slicer

import (
	"errors"
	"syscall"
)

// detachAttr has no detaching to ask for on this platform.
func detachAttr() *syscall.SysProcAttr { return nil }

// canExecute has no execute permission to check on this platform.
func canExecute(string) error { return nil }

// isMissingPath is a stat error that, besides fs.ErrNotExist, 0.8.8
// reported as a missing file: ENOTDIR, a path through a regular file.
func isMissingPath(err error) bool { return errors.Is(err, syscall.ENOTDIR) }
