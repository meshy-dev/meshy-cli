//go:build !windows

package operations

import "os"

func openShared(path string) (*os.File, error) { return os.Open(path) }
