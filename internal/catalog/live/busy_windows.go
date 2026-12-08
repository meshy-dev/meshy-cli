package live

import (
	"errors"

	"golang.org/x/sys/windows"
)

// busy reports whether err is a file another process holds for a moment:
// on Windows, the cache file while another run renames its new copy onto
// it.
func busy(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }
