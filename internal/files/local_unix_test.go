//go:build unix

package files

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A saved task body (it can hold signed links) is created readable by its
// owner alone, less the umask, as 0.8.8 created it, while the sidecar beside
// a download is created 0644 less the umask; with hard links and without.
func TestSaveJSONIsPrivate(t *testing.T) {
	for _, hardLinks := range []bool{true, false} {
		if !hardLinks {
			old := link
			t.Cleanup(func() { link = old })
			link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
		}
		for umask, want := range map[int][2]os.FileMode{0o022: {0o600, 0o644}, 0o277: {0o400, 0o400}} {
			dir := t.TempDir()
			old := syscall.Umask(umask)
			saved, _, err := SaveJSON(filepath.Join(dir, "task.json"), "", []byte(`{"id":"t"}`), "--save-json target")
			other := filepath.Join(dir, "other.json")
			if err == nil {
				_, err = writeFile(other, []byte("{}\n"), false)
			}
			syscall.Umask(old)
			if err != nil {
				t.Fatal(err)
			}
			for i, p := range []string{saved, other} {
				if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want[i] {
					t.Errorf("hard links %v, umask %03o: %s has mode %v (%v), want %v", hardLinks, umask, filepath.Base(p), fi.Mode().Perm(), err, want[i])
				}
			}
		}
	}
}
