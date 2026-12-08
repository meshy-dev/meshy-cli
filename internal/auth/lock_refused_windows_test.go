package auth

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"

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
		_, err := lockFile(t.Context(), file)
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeLocalIO || e.Retryable || !errors.Is(e.Err, errWriteRefused) {
			t.Errorf("lockFile = %v; want local_io marked as a refused write", err)
		}
	})
}
