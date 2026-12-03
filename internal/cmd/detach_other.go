//go:build !windows

package cmd

import "syscall"

// detachedProcess makes a child that outlives the CLI: a session of its own,
// so the terminal's hang-up and Ctrl-C do not reach it.
func detachedProcess() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
