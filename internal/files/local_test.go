package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// PublishNew is what keeps mesh prepare-print from replacing a file that
// appeared after its up-front check, with hard links and without them.
func TestPublishNewReplacesNothing(t *testing.T) {
	for _, hardLinks := range []bool{true, false} {
		if !hardLinks {
			old := link
			t.Cleanup(func() { link = old })
			link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "m.print.obj")
		if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, ".tmp")
		if err := os.WriteFile(tmp, []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := PublishNew(tmp, target); !errors.Is(err, ErrExists) {
			t.Errorf("hard links %v: err = %v, want ErrExists", hardLinks, err)
		}
		if b, _ := os.ReadFile(target); string(b) != "keep" {
			t.Errorf("hard links %v: target = %q", hardLinks, b)
		}
		if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("hard links %v: the temporary file is left: %v", hardLinks, err)
		}
	}
}
