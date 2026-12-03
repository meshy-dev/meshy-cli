package slicer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// fakeProcess is a launch process that never ran.
type fakeProcess struct {
	pid      int
	exit     *int
	waited   []time.Duration
	released bool
}

func (p *fakeProcess) PID() int { return p.pid }

func (p *fakeProcess) WaitExit(timeout time.Duration) *int {
	p.waited = append(p.waited, timeout)
	return p.exit
}

// Release forgets the process id, as os.Process.Release does.
func (p *fakeProcess) Release() { p.released, p.pid = true, -1 }

// spawnCall is one call of a recording Spawner.
type spawnCall struct {
	command string
	args    []string
}

// recorder returns a Spawner that records its calls and starts nothing.
func recorder(proc *fakeProcess, err error) (Spawner, *[]spawnCall) {
	var calls []spawnCall
	return func(command string, args []string) (Process, error) {
		calls = append(calls, spawnCall{command, slices.Clone(args)})
		if err != nil {
			return nil, err
		}
		return proc, nil
	}, &calls
}

// refuseSpawn fails the test if a launch is attempted.
func refuseSpawn(t *testing.T) Spawner {
	return func(command string, args []string) (Process, error) {
		t.Errorf("launch attempted: %s %q", command, args)
		return nil, errors.New("tests do not launch")
	}
}

func intp(n int) *int { return &n }

// modelDir holds model.STL, notes.txt, .stl, a., a directory dir.stl and a
// regular file notdir.txt.
func modelDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"model.STL", "notes.txt", ".stl", "a.", "notdir.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("solid x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "dir.stl"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func darwinEnv() Env {
	return Env{Platform: "darwin", Home: "/Users/u", Exists: setOf("/Applications/OrcaSlicer.app"), ReadDir: dirs(nil), Which: noWhich}
}

// errorJSON is the error object of the failure envelope err prints.
func errorJSON(t *testing.T, err error) string {
	t.Helper()
	e, ok := errors.AsType[*output.Error](err)
	if !ok {
		t.Fatalf("error %v (%T) is not an *output.Error", err, err)
	}
	return jsonOf(t, output.Failure("slicer.open", e).Error)
}

func TestOpenOnMacOSWaitsForTheOpenHelper(t *testing.T) {
	dir := modelDir(t)
	file := filepath.Join(dir, "model.STL")
	proc := &fakeProcess{pid: 4242, exit: intp(0)}
	spawn, calls := recorder(proc, nil)
	launch, err := Open(file, "OrcaSlicer", OpenOptions{Env: darwinEnv(), Spawn: spawn})
	if err != nil {
		t.Fatal(err)
	}
	fileJSON, _ := json.Marshal(file)
	want := `{"launch_requested":true,` +
		`"slicer":{"id":"orca-slicer","name":"OrcaSlicer","path":"/Applications/OrcaSlicer.app","multicolor":true,"platform":"darwin"},` +
		`"file":` + string(fileJSON) + `,"pid":4242,"argv":["open","-a","/Applications/OrcaSlicer.app",` + string(fileJSON) + `],` +
		`"platform":"darwin","launcher":{"command":"open","exit_code":0}}`
	if got := jsonOf(t, launch); got != want {
		t.Errorf("launch:\n got %s\nwant %s", got, want)
	}
	if wantCalls := []spawnCall{{"open", []string{"-a", "/Applications/OrcaSlicer.app", file}}}; !slices.EqualFunc(*calls, wantCalls, func(a, b spawnCall) bool {
		return a.command == b.command && slices.Equal(a.args, b.args)
	}) {
		t.Errorf("spawned %q, want %q", *calls, wantCalls)
	}
	if !slices.Equal(proc.waited, []time.Duration{5 * time.Second}) || proc.released {
		t.Errorf("waited %v, released %v; want one wait of 5s and no release", proc.waited, proc.released)
	}
}

func TestOpenOnMacOSReportsAHelperStillRunning(t *testing.T) {
	file := filepath.Join(modelDir(t), "model.STL")
	proc := &fakeProcess{pid: 7}
	spawn, _ := recorder(proc, nil)
	launch, err := Open(file, "orca-slicer", OpenOptions{Env: darwinEnv(), Spawn: spawn, LauncherTimeout: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonOf(t, launch.Launcher); got != `{"command":"open","exit_code":null}` {
		t.Errorf("launcher = %s", got)
	}
	if !slices.Equal(proc.waited, []time.Duration{10 * time.Millisecond}) {
		t.Errorf("waited %v, want 10ms", proc.waited)
	}
}

func TestOpenOnMacOSFailsWhenTheHelperFails(t *testing.T) {
	file := filepath.Join(modelDir(t), "model.STL")
	spawn, _ := recorder(&fakeProcess{pid: 7, exit: intp(1)}, nil)
	_, err := Open(file, "orca-slicer", OpenOptions{Env: darwinEnv(), Spawn: spawn})
	fileJSON, _ := json.Marshal(file)
	msg, _ := json.Marshal("open exited with code 1: OrcaSlicer at /Applications/OrcaSlicer.app did not accept " + file)
	want := `{"code":"local_io","message":` + string(msg) + `,"http_status":null,"retryable":false,"recovery":null,` +
		`"details":{"argv":["open","-a","/Applications/OrcaSlicer.app",` + string(fileJSON) + `],"exit_code":1}}`
	if got := errorJSON(t, err); got != want {
		t.Errorf("error:\n got %s\nwant %s", got, want)
	}
}

func TestOpenElsewhereRunsTheDetectedPathWithoutWaiting(t *testing.T) {
	file := filepath.Join(modelDir(t), "model.STL")
	for _, tc := range []struct {
		env  Env
		path string
	}{
		{Env{Platform: "linux", Exists: setOf(), ReadDir: dirs(nil), Which: func(name string) string {
			return map[string]string{"orca-slicer": "/opt/orca/orca-slicer"}[name]
		}}, "/opt/orca/orca-slicer"},
		{Env{Platform: "win32", Exists: setOf(`C:\Program Files\OrcaSlicer\orca-slicer.exe`), ReadDir: dirs(nil), Which: noWhich},
			`C:\Program Files\OrcaSlicer\orca-slicer.exe`},
	} {
		proc := &fakeProcess{pid: 99}
		spawn, calls := recorder(proc, nil)
		launch, err := Open(file, "orca-slicer", OpenOptions{Env: tc.env, Spawn: spawn})
		if err != nil {
			t.Fatalf("%s: %v", tc.env.Platform, err)
		}
		if len(*calls) != 1 || (*calls)[0].command != tc.path || !slices.Equal((*calls)[0].args, []string{file}) {
			t.Errorf("%s: spawned %q", tc.env.Platform, *calls)
		}
		if launch.Launcher != nil || !slices.Equal(launch.Argv, []string{tc.path, file}) || launch.PID != 99 || launch.Platform != tc.env.Platform {
			t.Errorf("%s: launch = %+v", tc.env.Platform, launch)
		}
		if len(proc.waited) != 0 || !proc.released {
			t.Errorf("%s: waited %v, released %v; want no wait and a release", tc.env.Platform, proc.waited, proc.released)
		}
	}
}

func TestOpenReportsAFailedStart(t *testing.T) {
	file := filepath.Join(modelDir(t), "model.STL")
	spawn, _ := recorder(nil, errors.New("boom"))
	_, err := Open(file, "orca-slicer", OpenOptions{Env: darwinEnv(), Spawn: spawn})
	if got, want := errorJSON(t, err), `{"code":"local_io","message":"failed to launch OrcaSlicer (open): boom","http_status":null,"retryable":false,"recovery":null}`; got != want {
		t.Errorf("error:\n got %s\nwant %s", got, want)
	}
}

func TestOpenRefusesAnUnknownOrUndetectedSlicer(t *testing.T) {
	file := filepath.Join(modelDir(t), "model.STL")
	const recovery = `"recovery":{"action":"run_hint","automatic":false,"command":"meshy slicer detect"},"hint":"meshy slicer detect"`
	for _, tc := range []struct {
		name, slicer string
		env          Env
		want         string
	}{
		{"unknown", "bambu", darwinEnv(),
			`{"code":"usage","message":"unknown slicer 'bambu'. Registered slicers: OrcaSlicer (orca-slicer), Bambu Studio (bambu-studio), ` +
				`Creality Print (creality-print), Elegoo Slicer (elegoo-slicer), Anycubic Slicer Next (anycubic-slicer-next), ` +
				`PrusaSlicer (prusa-slicer), UltiMaker Cura (ultimaker-cura)","http_status":null,"retryable":false,"recovery":null}`},
		{"not installed on macOS", "Elegoo Slicer", darwinEnv(),
			`{"code":"not_found","message":"Elegoo Slicer is not installed in a known location on darwin","http_status":null,"retryable":false,` +
				recovery + `,"details":{"checked":["/Applications/ElegooSlicer.app","/Users/u/Applications/ElegooSlicer.app"]}}`},
		{"not installed on Windows", "ultimaker-cura", Env{Platform: "win32", Vars: map[string]string{"ProgramFiles": `D:\PF`}, Exists: setOf(), ReadDir: dirs(nil), Which: noWhich},
			`{"code":"not_found","message":"UltiMaker Cura is not installed in a known location on win32","http_status":null,"retryable":false,` +
				recovery + `,"details":{"checked":["D:\\PF\\UltiMaker Cura*\\UltiMaker-Cura.exe","C:\\Program Files (x86)\\UltiMaker Cura*\\UltiMaker-Cura.exe"]}}`},
		{"not on PATH", "prusa-slicer", Env{Platform: "linux", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich},
			`{"code":"not_found","message":"PrusaSlicer is not installed in a known location on linux","http_status":null,"retryable":false,` +
				recovery + `,"details":{"checked":["prusa-slicer on PATH"]}}`},
		{"unsupported on Linux", "creality-print", Env{Platform: "linux", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich},
			`{"code":"not_found","message":"Creality Print cannot be detected on linux: no registered Linux executable","http_status":null,"retryable":false,` +
				recovery + `,"details":{"checked":[]}}`},
		{"unknown platform", "orca-slicer", Env{Platform: "aix", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich},
			`{"code":"not_found","message":"OrcaSlicer cannot be detected on aix: no detection rule for platform 'aix'","http_status":null,"retryable":false,` +
				recovery + `,"details":{"checked":[]}}`},
	} {
		_, err := Open(file, tc.slicer, OpenOptions{Env: tc.env, Spawn: refuseSpawn(t)})
		if got := errorJSON(t, err); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestOpenChecksTheFileBeforeLaunching(t *testing.T) {
	dir := modelDir(t)
	abs := func(name string) string { return filepath.Join(dir, name) }
	exts := "expected one of obj, stl, 3mf, glb, gltf, step, stp, ply, amf"
	for _, tc := range []struct {
		file, cwd string
		code      output.Code
		message   string
	}{
		{abs("missing.stl"), "", output.CodeNotFound, "model file not found: " + abs("missing.stl")},
		{"missing.stl", dir, output.CodeNotFound, "model file not found: " + abs("missing.stl")},
		{abs(filepath.Join("notdir.txt", "inner.stl")), "", output.CodeNotFound, "model file not found: " + abs(filepath.Join("notdir.txt", "inner.stl"))},
		{abs("dir.stl"), "", output.CodeNotFound, "model path is not a regular file: " + abs("dir.stl")},
		{"notes.txt", dir, output.CodeUsage, "unsupported model file extension '.txt' for " + abs("notes.txt") + "; " + exts},
		{abs(".stl"), "", output.CodeUsage, "unsupported model file extension '(none)' for " + abs(".stl") + "; " + exts},
		{abs("a."), "", output.CodeUsage, "unsupported model file extension '(none)' for " + abs("a.") + "; " + exts},
	} {
		_, err := Open(tc.file, "orca-slicer", OpenOptions{Env: darwinEnv(), Cwd: tc.cwd, Spawn: refuseSpawn(t)})
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != tc.code || e.Message != tc.message || e.Details != nil || e.Recovery != nil {
			t.Errorf("Open(%s): %#v\nwant %s: %s", tc.file, err, tc.code, tc.message)
		}
	}
}

func TestOpenReportsAnUnreadableFileAsLocalIO(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this process cannot search")
	}
	dir := modelDir(t)
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "m.stl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	_, err := Open(filepath.Join(locked, "m.stl"), "orca-slicer", OpenOptions{Env: darwinEnv(), Spawn: refuseSpawn(t)})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO || !strings.HasPrefix(e.Message, "cannot access "+filepath.Join(locked, "m.stl")+": ") {
		t.Errorf("Open: %#v, want local_io", err)
	}
}
