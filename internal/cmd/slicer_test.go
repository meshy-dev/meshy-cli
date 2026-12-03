package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/slicer"
)

// noSlicerLaunch makes any launch fail the test: no test opens a real
// slicer, or runs the macOS open helper.
func noSlicerLaunch(t *testing.T) {
	t.Helper()
	setSlicerSpawn(t, func(command string, args []string) (slicer.Process, error) {
		t.Errorf("slicer open tried to launch %s %q", command, args)
		return nil, errors.New("tests do not launch slicers")
	})
}

func setSlicerSpawn(t *testing.T, spawn slicer.Spawner) {
	t.Helper()
	saved := slicerSpawn
	slicerSpawn = spawn
	t.Cleanup(func() { slicerSpawn = saved })
}

// slicerGetenv reads env first, then this process's environment.
func slicerGetenv(env map[string]string) func(string) string {
	return func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return os.Getenv(k)
	}
}

// runSlicerCLI runs this CLI's built-in commands in dir with --format json,
// reading the environment as the real binary does, with env laid over it.
// It changes the working directory, so a test that calls it cannot be
// parallel.
func runSlicerCLI(t *testing.T, dir string, env map[string]string, args ...string) run {
	t.Helper()
	t.Chdir(dir)
	var out, errOut bytes.Buffer
	code := execute(t.Context(), Options{
		Args:   append(slices.Clone(args), "--format", "json"),
		Stdout: &out,
		Stderr: &errOut,
		Getenv: slicerGetenv(env),
	}, builtins()...)
	return run{code, out.String(), errOut.String()}
}

// slicerTempDir is a new temporary directory spelled without symbolic links
// (macOS's /var is /private/var), so Node's cwd and Go's agree.
func slicerTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeSlicerFile(t *testing.T, path string, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mkdirSlicer(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// slicerTree builds, under dir, a fake install of OrcaSlicer for this host
// and returns the variables that point detection at it, plus the ids of
// the slicers it does not detect.
func slicerTree(t *testing.T, dir string) (env map[string]string, undetected []string) {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		home := filepath.Join(dir, "home")
		mkdirSlicer(t, filepath.Join(home, "Applications", "OrcaSlicer.app"))
		env = map[string]string{"HOME": home}
		for _, s := range slicer.Registered() {
			// A slicer installed on this Mac would be detected in
			// /Applications; leave it out.
			if _, err := os.Stat(filepath.Join("/Applications", s.MacApp+".app")); s.ID != "orca-slicer" && err != nil {
				undetected = append(undetected, s.ID)
			}
		}
	case "linux":
		bin := filepath.Join(dir, "bin")
		writeSlicerFile(t, filepath.Join(bin, "orca-slicer"), "#!/bin/sh\nexit 0\n", 0o755)
		// Not executable, so not detected.
		writeSlicerFile(t, filepath.Join(bin, "bambu-studio"), "#!/bin/sh\nexit 0\n", 0o644)
		env = map[string]string{"PATH": bin}
		undetected = []string{"bambu-studio", "creality-print", "elegoo-slicer", "anycubic-slicer-next", "prusa-slicer", "ultimaker-cura"}
	case "windows":
		pf, pf86 := filepath.Join(dir, "pf"), filepath.Join(dir, "pf86")
		writeSlicerFile(t, filepath.Join(pf86, "OrcaSlicer", "orca-slicer.exe"), "", 0o644)
		writeSlicerFile(t, filepath.Join(pf, "Creality Print 5.1", "CrealityPrint.exe"), "", 0o644)
		mkdirSlicer(t, filepath.Join(pf, "Creality Print 10.0"))
		// Windows sets a 64-bit process's ProgramFiles from ProgramW6432 as
		// it starts, so 0.8.8's node sees pf only when both name it. This
		// CLI reads ProgramFiles alone, here from the map.
		env = map[string]string{"ProgramFiles": pf, "ProgramW6432": pf, "ProgramFiles(x86)": pf86}
		undetected = []string{"bambu-studio", "elegoo-slicer", "anycubic-slicer-next", "prusa-slicer", "ultimaker-cura"}
	default:
		t.Skipf("no fake slicer install for %s", runtime.GOOS)
	}
	return env, undetected
}

// fakeSlicerProcess is a launch process that never ran.
type fakeSlicerProcess struct{}

func (fakeSlicerProcess) PID() int                    { return 4242 }
func (fakeSlicerProcess) WaitExit(time.Duration) *int { code := 0; return &code }
func (fakeSlicerProcess) Release()                    {}

func TestSlicerDetectReportsThisMachine(t *testing.T) {
	noSlicerLaunch(t)
	r := runSlicerCLI(t, slicerTempDir(t), nil, "slicer", "detect")
	env := r.envelope(t)
	result, _ := env["result"].(map[string]any)
	if r.code != 0 || env["ok"] != true || env["command"] != "slicer.detect" || result["platform"] != slicer.NodePlatform(runtime.GOOS) {
		t.Fatalf("slicer detect: exit %d\n%s", r.code, r.stdout)
	}
	if _, ok := result["slicers"].([]any); !ok {
		t.Errorf("slicers is not a list: %s", r.stdout)
	}
}

func TestSlicerOpenLaunchesTheDetectedSlicer(t *testing.T) {
	dir := slicerTempDir(t)
	env, _ := slicerTree(t, dir)
	model := filepath.Join(dir, "model.stl")
	writeSlicerFile(t, model, "solid x\n", 0o644)
	var calls [][]string
	setSlicerSpawn(t, func(command string, args []string) (slicer.Process, error) {
		calls = append(calls, append([]string{command}, args...))
		return fakeSlicerProcess{}, nil
	})

	r := runSlicerCLI(t, dir, env, "slicer", "open", "--slicer", "OrcaSlicer", "--file", "model.stl")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	var got struct {
		Result slicer.Launch `json:"result"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatal(err)
	}
	// The detected path: the fake install, or on a Mac one in
	// /Applications.
	var path string
	for _, d := range slicer.Detect(slicer.HostEnv(slicerGetenv(env))).Slicers {
		if d.ID == "orca-slicer" {
			path = d.Path
		}
	}
	wantArgv := []string{path, model}
	if runtime.GOOS == "darwin" {
		wantArgv = []string{"open", "-a", path, model}
	}
	l := got.Result
	if !l.LaunchRequested || l.Slicer.Path != path || l.File != model || l.PID != 4242 || !slices.Equal(l.Argv, wantArgv) ||
		len(calls) != 1 || !slices.Equal(calls[0], wantArgv) {
		t.Errorf("launch = %+v, spawned %q; want argv %q", l, calls, wantArgv)
	}
	if (l.Launcher != nil) != (runtime.GOOS == "darwin") {
		t.Errorf("launcher = %+v", l.Launcher)
	}
}

func TestSlicerRefusesBadCommandLines(t *testing.T) {
	noSlicerLaunch(t)
	dir := slicerTempDir(t)
	for _, args := range [][]string{
		{"slicer", "detect", "extra"},
		{"slicer", "detect", "-o", "out"},
		{"slicer", "open", "--slicer", "orca-slicer"},
		{"slicer", "open", "--file", "model.stl"},
		{"slicer", "open", "--slicer", "bambu", "--file", "model.stl"},
	} {
		r := runSlicerCLI(t, dir, nil, args...)
		env := r.envelope(t)
		e, _ := env["error"].(map[string]any)
		if r.code != 2 || e["code"] != "usage" || env["result"] != nil {
			t.Errorf("%q: exit %d\n%s", args, r.code, r.stdout)
		}
	}
}

// slicerOutcome is what this CLI and 0.8.8 must agree on, as compact JSON
// that keeps the key order: the exit code, ok, the error's code, hint,
// recovery and details, and the result.
type slicerOutcome struct {
	Exit      int
	OK        bool
	ErrorCode string
	Hint      string
	Recovery  string
	Details   string
	Result    string
}

func slicerOutcomeOf(t *testing.T, exit int, stdout []byte) slicerOutcome {
	t.Helper()
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code     string          `json:"code"`
			Hint     string          `json:"hint"`
			Recovery json.RawMessage `json:"recovery"`
			Details  json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stdout, &env); err != nil {
		t.Fatalf("stdout is not one JSON envelope: %v\n%s", err, stdout)
	}
	compact := func(raw json.RawMessage) string {
		if len(raw) == 0 {
			return ""
		}
		var b bytes.Buffer
		if err := json.Compact(&b, raw); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	o := slicerOutcome{Exit: exit, OK: env.OK, Result: compact(env.Result)}
	if env.Error != nil {
		o.ErrorCode, o.Hint = env.Error.Code, env.Error.Hint
		o.Recovery, o.Details = compact(env.Error.Recovery), compact(env.Error.Details)
	}
	return o
}

// runTSSlicer runs meshy-cli 0.8.8 as runTS does, with env added to its
// environment, and keeps the parts of the envelope slicerOutcome compares.
func runTSSlicer(t *testing.T, dir string, env map[string]string, args ...string) slicerOutcome {
	t.Helper()
	script := ts088(t)
	var environ []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MESHY_") && !strings.HasPrefix(kv, "DSH_") {
			environ = append(environ, kv)
		}
	}
	environ = append(environ, "MESHY_CONFIG_DIR="+t.TempDir())
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	c := exec.Command("node", append([]string{script}, append(slices.Clone(args), "--format", "json", "--no-update-check")...)...)
	c.Dir = dir
	c.Env = environ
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
	return slicerOutcomeOf(t, code, stdout.Bytes())
}

func runGoSlicer(t *testing.T, dir string, env map[string]string, args ...string) slicerOutcome {
	t.Helper()
	r := runSlicerCLI(t, dir, env, args...)
	return slicerOutcomeOf(t, r.code, []byte(r.stdout))
}

func sameSlicerOutcome(t *testing.T, name string, got, want slicerOutcome) {
	t.Helper()
	if got != want {
		g, _ := json.MarshalIndent(got, "", "  ")
		w, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("%s: this CLI and 0.8.8 differ\nthis CLI: %s\n0.8.8:    %s", name, g, w)
	}
}

// TestSlicerMatches088 runs the same command lines through both CLIs. Every
// slicer open here fails before a process would start: an unknown or
// undetected slicer, or a model file that is missing, a directory, of the
// wrong type or unreadable.
func TestSlicerMatches088(t *testing.T) {
	ts088(t)
	noSlicerLaunch(t)
	dir := slicerTempDir(t)
	tree, undetected := slicerTree(t, dir)
	for _, name := range []string{"notes.txt", ".stl", "notdir.txt"} {
		writeSlicerFile(t, filepath.Join(dir, name), "solid x\n", 0o644)
	}
	mkdirSlicer(t, filepath.Join(dir, "dir.stl"))
	missing := filepath.Join(dir, "missing.stl")

	type tc struct {
		name string
		env  map[string]string
		args []string
		// parse marks a command line the parser refuses: the two CLIs'
		// parsers word it differently, and 0.8.8 adds its parser's code as
		// details, so only the exit code, ok and the error code compare.
		parse bool
	}
	open := func(slicer, file string) []string {
		return []string{"slicer", "open", "--slicer", slicer, "--file", file}
	}
	cases := []tc{
		{name: "detect on this machine", args: []string{"slicer", "detect"}},
		{name: "detect in the fake install", env: tree, args: []string{"slicer", "detect"}},
		{name: "unknown slicer", env: tree, args: open("nope", missing)},
		{name: "display name, padded", env: tree, args: open("  OrcaSlicer ", missing)},
		{name: "missing file", env: tree, args: open("orca-slicer", missing)},
		{name: "missing relative file", env: tree, args: open("orca-slicer", "missing.stl")},
		{name: "path through a file", env: tree, args: open("orca-slicer", filepath.Join(dir, "notdir.txt", "inner.stl"))},
		{name: "directory", env: tree, args: open("orca-slicer", filepath.Join(dir, "dir.stl"))},
		{name: "wrong extension", env: tree, args: open("orca-slicer", "notes.txt")},
		{name: "no extension", env: tree, args: open("orca-slicer", filepath.Join(dir, ".stl"))},
		{name: "detect with an argument", args: []string{"slicer", "detect", "extra"}, parse: true},
		{name: "detect with -o", args: []string{"slicer", "detect", "-o", "out"}, parse: true},
		{name: "open without --file", args: []string{"slicer", "open", "--slicer", "orca-slicer"}, parse: true},
	}
	for _, id := range undetected {
		cases = append(cases, tc{name: "undetected " + id, env: tree, args: open(id, missing)})
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		writeSlicerFile(t, filepath.Join(locked, "m.stl"), "solid x\n", 0o644)
		if err := os.Chmod(locked, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		cases = append(cases, tc{name: "unreadable file", env: tree, args: open("orca-slicer", filepath.Join(locked, "m.stl"))})
	}

	for _, c := range cases {
		want := runTSSlicer(t, dir, c.env, c.args...)
		got := runGoSlicer(t, dir, c.env, c.args...)
		if c.parse {
			got = slicerOutcome{Exit: got.Exit, OK: got.OK, ErrorCode: got.ErrorCode}
			want = slicerOutcome{Exit: want.Exit, OK: want.OK, ErrorCode: want.ErrorCode}
		}
		if want.OK && strings.HasPrefix(c.args[1], "open") {
			t.Fatalf("%s: 0.8.8 launched a slicer", c.name)
		}
		sameSlicerOutcome(t, c.name, got, want)
	}
}

// TestSlicerLaunchMatches088OnLinux is the one comparison that launches:
// both CLIs start a fake orca-slicer, a script that exits at once.
func TestSlicerLaunchMatches088OnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has a fake slicer safe to launch")
	}
	ts088(t)
	setSlicerSpawn(t, nil)
	dir := slicerTempDir(t)
	tree, _ := slicerTree(t, dir)
	writeSlicerFile(t, filepath.Join(dir, "model.stl"), "solid x\n", 0o644)
	args := []string{"slicer", "open", "--slicer", "orca-slicer", "--file", "model.stl"}
	want := runTSSlicer(t, dir, tree, args...)
	got := runGoSlicer(t, dir, tree, args...)
	// The process ids differ; each must be a number.
	pid := regexp.MustCompile(`"pid":[1-9][0-9]*,`)
	for _, o := range []*slicerOutcome{&got, &want} {
		if !pid.MatchString(o.Result) {
			t.Fatalf("no pid in %s", o.Result)
		}
		o.Result = pid.ReplaceAllString(o.Result, `"pid":"<pid>",`)
	}
	sameSlicerOutcome(t, "launch", got, want)
}
