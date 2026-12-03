package files

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A directory made case-sensitive holds ws and WS as two directories. A
// file in WS is outside the workspace ws, though the two names differ only
// in case.
func TestWithinTellsCaseVariantsApart(t *testing.T) {
	parent := caseSensitiveDir(t)
	ws, other := filepath.Join(parent, "ws"), filepath.Join(parent, "WS")
	for _, d := range []string{ws, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if sameDir(ws, other) {
		t.Fatalf("%s and %s are one directory; the case-sensitive flag did not take", ws, other)
	}
	for _, target := range []string{other, filepath.Join(other, "m.obj"), filepath.Join(other, "new", "m.obj")} {
		if real, err := within(target, ws, "the file"); err == nil {
			realRoot, _ := realPath(ws)
			t.Errorf("within(%s, %s) passed as %s (root %s), want outside", target, ws, real, realRoot)
		}
	}
	for _, target := range []string{ws, filepath.Join(ws, "m.obj"), filepath.Join(ws, "new", "m.obj")} {
		if _, err := within(target, ws, "the file"); err != nil {
			t.Errorf("within(%s, %s): %v", target, ws, err)
		}
	}
}

// In an ordinary directory, which ignores case, ws and WS are two
// spellings of one directory, and either may name the workspace.
func TestWithinTakesEitherSpellingOfOneDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"WS", "ws"}, {"ws", "WS"}} {
		target, root := filepath.Join(parent, c[0], "m.obj"), filepath.Join(parent, c[1])
		if _, err := within(target, root, "the file"); err != nil {
			t.Errorf("within(%s, %s): %v", target, root, err)
		}
	}
}

// caseSensitiveDir is a new empty directory whose entries are told apart by
// case. It skips the test where Windows cannot make one (it needs the
// write-attributes right and Windows 10 1803 or later), but fails it on
// GitHub Actions: CI has to show that the check holds.
func caseSensitiveDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out, err := exec.Command("fsutil.exe", "file", "setCaseSensitiveInfo", dir, "enable").CombinedOutput()
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("fsutil file setCaseSensitiveInfo %s enable: %v: %s", dir, err, out)
		}
		t.Skipf("cannot make a case-sensitive directory here: fsutil file setCaseSensitiveInfo: %v: %s", err, out)
	}
	return dir
}
