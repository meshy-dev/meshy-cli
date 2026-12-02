package notifier

import "syscall"

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

// prepareParent gives the parent a console, which a child that is not
// detached would share.
func prepareParent() { kernel32.NewProc("AllocConsole").Call() }

// childDetached reports whether this process has no console.
func childDetached() bool {
	w, _, _ := kernel32.NewProc("GetConsoleWindow").Call()
	return w == 0
}
