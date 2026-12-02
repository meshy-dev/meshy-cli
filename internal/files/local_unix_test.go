//go:build unix

package files

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A saved task body (it can hold signed links) is readable by its owner
// alone, as 0.8.8 wrote it, while the sidecar beside a download keeps the
// umask; with hard links and without them.
func TestSaveJSONIsPrivate(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	for _, hardLinks := range []bool{true, false} {
		if !hardLinks {
			old := link
			t.Cleanup(func() { link = old })
			link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
		}
		dir := t.TempDir()
		saved, _, err := SaveJSON(filepath.Join(dir, "task.json"), "", []byte(`{"id":"t"}`), "--save-json target")
		if err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(dir, "other.json")
		if _, err := writeFile(other, []byte("{}\n"), false); err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]os.FileMode{saved: 0o600, other: 0o644} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
				t.Errorf("hard links %v: %s has mode %v (%v), want %v", hardLinks, filepath.Base(p), fi.Mode().Perm(), err, want)
			}
		}
	}
}
