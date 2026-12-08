//go:build !windows

package live

// busy reports whether err is a file another process holds for a moment;
// only Windows refuses to open a file that another process is replacing.
func busy(error) bool { return false }
