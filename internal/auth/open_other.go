//go:build !windows

package auth

import "os"

// openShared opens a file for reading; on Unix a rename over an open file
// always succeeds.
func openShared(name string) (*os.File, error) { return os.Open(name) }
