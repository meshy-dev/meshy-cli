//go:build unix

package files

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Saved files and the sidecar take the user's umask, as any saved file
// does (the sidecar holds signed links), but never more than 0644: only the
// owner may change what a later download may replace.
func TestDownloadKeepsTheUmask(t *testing.T) {
	for umask, want := range map[int]os.FileMode{0o077: 0o600, 0o002: 0o644, 0o022: 0o644} {
		old := syscall.Umask(umask)
		h := newFileHost(t)
		h.set("/o/model.glb", served{body: glbBody})
		d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`), Output: outDir(t)})
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{d.Files[0].Path, *d.MetadataPath} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
				t.Errorf("umask %03o: %s has mode %v (%v), want %v", umask, filepath.Base(p), fi.Mode().Perm(), err, want)
			}
		}
	}
}

// The output directory turned into a link out of the workspace while a
// file is on its way is caught before the file is written: when the answer
// arrives (before the temporary file), and when the transfer ends (before
// the file is put in place).
func TestDownloadChecksThePathsAgainBeforeWriting(t *testing.T) {
	for _, when := range []string{"before the answer", "during the transfer"} {
		t.Run(when, func(t *testing.T) {
			ws := t.TempDir()
			dir := filepath.Join(ws, "out")
			outside := t.TempDir()
			swap := func() {
				os.Rename(dir, dir+".moved")
				os.Symlink(outside, dir)
			}
			h := newFileHost(t)
			f := served{body: glbBody}
			if when == "before the answer" {
				// Without the check before the temporary file is created,
				// creating it out there fails instead.
				os.Chmod(outside, 0o500)
				t.Cleanup(func() { os.Chmod(outside, 0o700) })
				done := false
				h.before = func() {
					if !done {
						done = true
						swap()
					}
				}
			} else {
				// Swap once the temporary file exists, so the transfer has
				// started writing inside the workspace.
				f.midway = func() {
					deadline := time.Now().Add(5 * time.Second)
					for time.Now().Before(deadline) {
						if m, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(m) > 0 {
							break
						}
						time.Sleep(time.Millisecond)
					}
					swap()
				}
			}
			h.set("/o/model.glb", f)
			_, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`), Output: dir, Workspace: ws})
			if codeOf(err) != output.CodeLocalIO || !strings.Contains(err.Error(), "outside") {
				t.Fatalf("error = %v, want local_io: outside the workspace", err)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("written outside the workspace: %v", entries)
			}
		})
	}
}
