//go:build unix

package slicer

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// detachAttr puts the slicer in a session of its own, as Node's detached
// spawn does, so a terminal closing or a Ctrl-C there does not reach it.
func detachAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// canExecute is access(2) with X_OK, the check 0.8.8 made on a file found
// on PATH.
func canExecute(path string) error { return unix.Access(path, unix.X_OK) }

// isMissingPath is a stat error that, besides fs.ErrNotExist, 0.8.8
// reported as a missing file: ENOTDIR, a path through a regular file.
func isMissingPath(err error) bool { return errors.Is(err, syscall.ENOTDIR) }
