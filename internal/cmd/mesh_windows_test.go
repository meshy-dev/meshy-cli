package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// In a directory made case-sensitive, WS is not the workspace ws:
// --in-place refuses the OBJ in WS and leaves every file as it was, and
// still replaces the one in ws.
func TestPreparePrintInPlaceTellsCaseVariantsApart(t *testing.T) {
	dir := caseSensitiveDir(t)
	for _, d := range []string{"ws", "WS"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "m.obj"), []byte(printCube), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, dir)
	t.Chdir(dir)

	r := runCLI(t, false, []string{"mesh", "prepare-print", "--format", "json", `WS\m.obj`, "--in-place", "--height-mm", "10", "--workspace", "ws"}, builtins()...)
	e, _ := r.envelope(t)["error"].(map[string]any)
	if r.code != output.ExitLocalIO || e == nil || e["code"] != string(output.CodeLocalIO) {
		t.Errorf("WS: exit %d, error %v; want %d %s", r.code, e, output.ExitLocalIO, output.CodeLocalIO)
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("files changed: %v", after)
	}

	r = runCLI(t, false, []string{"mesh", "prepare-print", "--format", "json", `ws\m.obj`, "--in-place", "--height-mm", "10", "--workspace", "ws"}, builtins()...)
	if r.code != 0 {
		t.Fatalf("ws: exit %d\n%s", r.code, r.stdout)
	}
	after := snapshot(t, dir)
	if after["ws/m.obj"] == printCube || after["WS/m.obj"] != printCube {
		t.Errorf("ws/m.obj should be replaced and WS/m.obj kept: %v", after)
	}
}

// caseSensitiveDir is a new empty directory whose entries are told apart by
// case, as in internal/files. Where Windows cannot make one it skips the
// test, but on GitHub Actions it fails it: CI has to show that the check
// holds.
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
