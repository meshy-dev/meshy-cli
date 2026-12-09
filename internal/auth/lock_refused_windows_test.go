package auth

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// A lock directory whose ACL lets this process read but not create files (a
// sandbox) refuses the lock file. Windows answers that with access denied,
// as it does while another process's lock is still being deleted, so the
// wait goes on; at its end there was no lock file to wait for, and the
// error carries the mark that makes an expired login exit 3 (cannotStore).
func TestLockFileTheDirectoryDeniesIsARefusedWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credentials.v2.json")
	locks := filepath.Dir(lockPathFor(file))
	if err := os.MkdirAll(locks, 0o700); err != nil {
		t.Fatal(err)
	}
	who := os.Getenv("USERDOMAIN") + `\` + os.Getenv("USERNAME")
	if out, err := exec.Command("icacls", locks, "/deny", who+":(WD,AD)").CombinedOutput(); err != nil {
		t.Fatalf("icacls /deny: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", locks, "/remove:d", who).Run() })
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := lockFile(t.Context(), file)
		if waited := time.Since(start); waited < lockTimeout {
			t.Errorf("returned after %v, want the whole %v wait", waited, lockTimeout)
		}
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeLocalIO || e.Retryable || !errors.Is(e.Err, errWriteRefused) {
			t.Errorf("lockFile = %v; want local_io marked as a refused write", err)
		}
	})
}

// A lock file another process has removed stays "delete pending" while a
// handle to it is still open, and creating it again is refused with the
// same access denied. There the lock file is still there: the wait goes on,
// and at its end the error is not a refused write (exit 11, not 3).
func TestDeletePendingLockIsNotARefusedWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credentials.v2.json")
	lock := lockPathFor(file)
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(lock)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	// FILE_DISPOSITION_INFO is one BOOLEAN: delete the file once the last
	// handle is closed, keeping its name until then.
	deleteFile := byte(1)
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &deleteFile, 1); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
		t.Fatal("created a lock file that is delete pending")
	} else if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("creating a delete-pending lock file = %v, want access denied", err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := lockFile(t.Context(), file)
		if waited := time.Since(start); waited < lockTimeout {
			t.Errorf("returned after %v, want the whole %v wait", waited, lockTimeout)
		}
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeLocalIO || errors.Is(e.Err, errWriteRefused) {
			t.Errorf("lockFile = %v; want local_io, not marked as a refused write", err)
		}
	})
}
