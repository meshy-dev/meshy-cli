package auth

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// A stale lock that the directory does not let this process remove (a
// sandbox) is a write the system refused: once the wait is over, the error
// carries the mark that makes an expired login exit 3 (cannotStore).
func TestUnremovableStaleLockIsARefusedWrite(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test user cannot write")
	}
	synctest.Test(t, func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "credentials.v2.json")
		lock := lockPathFor(file)
		if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * lockStale)
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(lock), 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(lock), 0o700) })
		_, err := lockFile(t.Context(), file)
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeLocalIO || e.Retryable || !errors.Is(e.Err, errWriteRefused) {
			t.Errorf("lockFile = %v; want local_io marked as a refused write", err)
		}
	})
}
