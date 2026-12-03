package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The local commands (view, inspect faces, mesh prepare-print, slicer) are
// ports of meshy-cli 0.8.8's. These helpers run the same command line
// through both CLIs so a test can show they agree: CI installs 0.8.8 and
// names it in MESHY_TEST_TS_CLI (see .github/workflows/go.yml); without it
// the comparisons are skipped.

// ts088 is the entry script of the installed meshy-cli 0.8.8 package.
func ts088(t *testing.T) string {
	t.Helper()
	pkg := os.Getenv("MESHY_TEST_TS_CLI")
	if pkg == "" {
		t.Skip("set MESHY_TEST_TS_CLI to an installed meshy-cli 0.8.8 package directory to compare with it")
	}
	b, err := os.ReadFile(filepath.Join(pkg, "package.json"))
	if err != nil {
		t.Fatalf("MESHY_TEST_TS_CLI: %v", err)
	}
	var meta struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &meta); err != nil || meta.Version != "0.8.8" {
		t.Fatalf("MESHY_TEST_TS_CLI is meshy-cli %q, want 0.8.8 (%v)", meta.Version, err)
	}
	return filepath.Join(pkg, "dist", "index.js")
}

// outcome is what the two CLIs must agree on: the exit code, ok, the error
// code, the result and the warning codes. Messages are prose and may be
// worded differently; schema_version differs by design.
type outcome struct {
	Code      int
	OK        bool
	ErrorCode any
	Result    any
	Warnings  []any
	// message is error.message: shown when the outcomes differ, never
	// compared.
	message any
}

func outcomeOf(t *testing.T, code int, stdout []byte) outcome {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(stdout, &env); err != nil {
		t.Fatalf("stdout is not one JSON envelope: %v\n%s", err, stdout)
	}
	o := outcome{Code: code, Result: env["result"]}
	o.OK, _ = env["ok"].(bool)
	if e, ok := env["error"].(map[string]any); ok {
		o.ErrorCode, o.message = e["code"], e["message"]
	}
	ws, _ := env["warnings"].([]any)
	o.Warnings = []any{}
	for _, w := range ws {
		if m, ok := w.(map[string]any); ok {
			o.Warnings = append(o.Warnings, m["code"])
		}
	}
	return o
}

// runTS runs meshy-cli 0.8.8 in dir with args and --format json, with a
// throwaway configuration directory, none of this process's MESHY_ or DSH_
// variables, plus extraEnv.
func runTS(t *testing.T, dir string, extraEnv []string, args ...string) outcome {
	t.Helper()
	script := ts088(t)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MESHY_") && !strings.HasPrefix(kv, "DSH_") {
			env = append(env, kv)
		}
	}
	env = append(env, "MESHY_CONFIG_DIR="+t.TempDir())
	c := exec.Command("node", append([]string{script}, append(args, "--format", "json", "--no-update-check")...)...)
	c.Dir = dir
	c.Env = append(env, extraEnv...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	code := 0
	if err := c.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("node %v: %v\n%s", args, err, stderr.String())
		}
		code = exit.ExitCode()
	}
	return outcomeOf(t, code, stdout.Bytes())
}

// runGo runs this CLI's built-in commands in dir with args and --format
// json. It changes the working directory, so a test that calls it cannot be
// parallel.
func runGo(t *testing.T, dir string, args ...string) outcome {
	t.Helper()
	t.Chdir(dir)
	r := runCLI(t, false, append(args, "--format", "json"), builtins()...)
	return outcomeOf(t, r.code, []byte(r.stdout))
}

// sameOutcome reports where got (this CLI) and want (0.8.8) differ.
func sameOutcome(t *testing.T, name string, got, want outcome) {
	t.Helper()
	gm, wm := got.message, want.message
	got.message, want.message = nil, nil
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", "  ")
		w, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("%s: this CLI and 0.8.8 differ\nthis CLI: %s\n  message: %v\n0.8.8:    %s\n  message: %v", name, g, gm, w, wm)
	}
}
