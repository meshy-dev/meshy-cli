package notifier

import (
	"errors"
	"syscall"
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

// prepareParent gives the parent a console, which a child that is not
// detached would share, and fails when the parent still has none: the
// test would then not show that the child leaves it.
func prepareParent() error {
	kernel32.NewProc("AllocConsole").Call()
	if !hasConsole() {
		return errors.New("the parent has no console")
	}
	return nil
}

// childDetached reports whether this process has no console.
func childDetached() bool { return !hasConsole() }

// hasConsole reports whether this process is attached to a console: the
// test takes a console code page as the sign of one, and GetConsoleCP
// fails, returning 0, when there is none.
func hasConsole() bool {
	cp, _, _ := kernel32.NewProc("GetConsoleCP").Call()
	return cp != 0
}
