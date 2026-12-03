//go:build windows

package cmd

import "syscall"

// detachedProcessFlag is DETACHED_PROCESS: the child has no console, so
// closing the CLI's window does not end it.
const detachedProcessFlag = 0x00000008

// detachedProcess makes a child that outlives the CLI: no console and a
// process group of its own, so Ctrl-C in the CLI's console does not reach
// it.
func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcessFlag}
}
