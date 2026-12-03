//go:build darwin || linux

package slicer

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// These start /bin/sh and /bin/sleep through the real Spawn, never a slicer
// or the macOS open helper.

func TestSpawnReportsTheExitCode(t *testing.T) {
	p, err := Spawn("/bin/sh", []string{"-c", "exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	if code := p.WaitExit(10 * time.Second); code == nil || *code != 3 {
		t.Errorf("exit code = %v, want 3", code)
	}
}

func TestSpawnReportsNoCodeForASignal(t *testing.T) {
	p, err := Spawn("/bin/sh", []string{"-c", "kill -9 $$"})
	if err != nil {
		t.Fatal(err)
	}
	if code := p.WaitExit(10 * time.Second); code != nil {
		t.Errorf("exit code = %d, want none for a process a signal ended", *code)
	}
}

func TestSpawnDetachesIntoItsOwnSession(t *testing.T) {
	p, err := Spawn("/bin/sleep", []string{"30"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(p.PID(), syscall.SIGKILL) })
	sid, err := unix.Getsid(p.PID())
	if err != nil {
		t.Fatal(err)
	}
	own, err := unix.Getsid(0)
	if err != nil {
		t.Fatal(err)
	}
	if sid != p.PID() || sid == own {
		t.Errorf("session %d (own %d), want the child to lead a new session %d", sid, own, p.PID())
	}
	if code := p.WaitExit(20 * time.Millisecond); code != nil {
		t.Errorf("exit code = %d, want none for a process still running", *code)
	}
}

// A detected path is executed as it is, never looked up on PATH again: a
// bare name runs the file of that name in the working directory.
func TestSpawnRunsABareNameFromTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", "/nonexistent")
	p, err := Spawn("tool", nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := p.WaitExit(10 * time.Second); code == nil || *code != 4 {
		t.Errorf("exit code = %v, want 4", code)
	}
}

func TestSpawnFailsForAMissingFile(t *testing.T) {
	if _, err := Spawn(filepath.Join(t.TempDir(), "missing"), nil); err == nil {
		t.Error("Spawn of a missing file succeeded")
	}
}
