package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/catalog/build"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

var update = flag.Bool("update", false, "rewrite the golden files under testdata")

// api is a mock v2 API for CLI runs.
type api struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []string // "METHOD /path?query body"
	handle func(w http.ResponseWriter, r *http.Request)
}

func newAPI(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *api {
	t.Helper()
	a := &api{handle: handle}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		line := r.Method + " " + r.URL.RequestURI()
		if len(b) > 0 {
			line += " " + string(b)
		}
		a.mu.Lock()
		a.got = append(a.got, line)
		a.mu.Unlock()
		a.handle(w, r)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *api) requests() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got)
}

// env is the environment of CLI runs against a: a fresh config directory
// and a key.
func (a *api) env(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"MESHY_BASE_URL_V2": a.srv.URL + "/openapi/v2",
		"MESHY_API_KEY":     "msy_test_key",
		"MESHY_CONFIG_DIR":  t.TempDir(),
		// Stored logins go to a key file, never the machine's keychain.
		"MESHY_KEYRING": "file",
	}
}

// runEnv runs the CLI with every command registered, in env, with waits
// skipped and a fixed clock.
func runEnv(t *testing.T, env map[string]string, args ...string) run {
	t.Helper()
	orig := newExecutor
	t.Cleanup(func() { newExecutor = orig })
	newExecutor = func(inv *Invocation) *exec.Executor {
		x := orig(inv)
		x.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
		x.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
		return x
	}
	// Through Execute, the entry point main calls, so the goldens also prove
	// what Execute registers.
	var out, errOut bytes.Buffer
	code := Execute(t.Context(), Options{
		Args:   args,
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return env[k] },
	})
	return run{code, out.String(), errOut.String()}
}

// golden compares stdout with testdata/exec/<name>.json, after replacing
// what changes from run to run, or with each spec update: the mock server's
// address, the config directory and the embedded spec's version and digest.
func golden(t *testing.T, name string, r run, env map[string]string, srv string) {
	t.Helper()
	got := strings.ReplaceAll(r.stdout, srv, "http://api.test")
	// The embedded spec's name changes with every spec update.
	if cat, err := catalog.Load(); err == nil {
		got = strings.ReplaceAll(got, cat.Spec.SHA256, "$SPEC_SHA256")
		got = strings.ReplaceAll(got, jsonString(cat.Spec.Version), "$SPEC_VERSION")
	}
	if dir := env["MESHY_CONFIG_DIR"]; dir != "" {
		got = strings.ReplaceAll(got, jsonString(dir), "$CONFIG")
		got = strings.ReplaceAll(got, dir, "$CONFIG")
	}
	if d := goldenDiff(t, filepath.Join("testdata", "exec", name+".json"), got); d != "" {
		t.Errorf("exit %d: %s\nstderr:\n%s", r.code, d, r.stderr)
	}
}

// goldenDiff says how got differs from the golden file at path, "" when it
// does not; with -update it writes the file instead.
func goldenDiff(t *testing.T, path, got string) string {
	t.Helper()
	if *update {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return ""
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/cmd -run %s -update)", err, t.Name())
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		return fmt.Sprintf("%s differs:\n--- got\n%s--- want\n%s", path, got, want)
	}
	return ""
}

// jsonString is how a path appears inside a JSON string (Windows
// backslashes are escaped).
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

const createdTask = `{"id":"0193a1b2-0000-7000-8000-000000000001","type":"remesh","status":"PENDING","progress":0,"input":{"input_task_id":"0193a1b2-0000-7000-8000-0000000000aa","target_polycount":30000},"output":null}`

var remesh = []string{"remesh", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--target-polycount", "30000", "--format", "json"}

// The scenarios of a create against the mock server, each an envelope on
// stdout and an exit code.
func TestCreateGolden(t *testing.T) {
	cases := []struct {
		name   string
		handle func(w http.ResponseWriter, r *http.Request)
		code   int
	}{
		{"create-accepted", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, createdTask)
		}, 0},
		{"create-rejected-400", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"type":"invalid_input","code":"parameter_out_of_range","message":"target_polycount must be at most 300000","doc_url":"https://docs.meshy.ai/api/v2/errors#parameter_out_of_range"}`)
		}, 4},
		{"create-5xx-unknown", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"type":"server_error","code":"internal_error","message":"Internal error","doc_url":null}`)
		}, 10},
		{"create-lost-unknown", func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAPI(t, tc.handle)
			env := a.env(t)
			r := runEnv(t, env, append(remesh, "--operation-id", "op-"+tc.name)...)
			if r.code != tc.code {
				t.Errorf("exit %d, want %d\n%s", r.code, tc.code, r.stderr)
			}
			if n := len(a.requests()); n != 1 {
				t.Errorf("%d requests, want exactly 1", n)
			}
			golden(t, tc.name, r, env, a.srv.URL)
		})
	}
}

func TestReplayGolden(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, createdTask)
	})
	env := a.env(t)
	if r := runEnv(t, env, append(remesh, "--operation-id", "op-replay")...); r.code != 0 {
		t.Fatalf("first run: exit %d %s", r.code, r.stderr)
	}

	r := runEnv(t, env, append(remesh, "--operation-id", "op-replay")...)
	if r.code != 0 {
		t.Errorf("replay: exit %d %s", r.code, r.stderr)
	}
	golden(t, "replay-same-request", r, env, a.srv.URL)

	other := slices.Clone(remesh)
	other[5] = "20000"
	r = runEnv(t, env, append(other, "--operation-id", "op-replay")...)
	if r.code != 2 {
		t.Errorf("replay of another request: exit %d, want 2", r.code)
	}
	golden(t, "replay-different-request", r, env, a.srv.URL)

	if n := len(a.requests()); n != 1 {
		t.Errorf("%d requests, want 1: replays send nothing", n)
	}

	r = runEnv(t, env, "operations", "show", "op-replay", "--format", "json")
	if r.code != 0 {
		t.Fatalf("operations show: exit %d %s", r.code, r.stderr)
	}
	op := r.envelope(t)["result"].(map[string]any)["operation"].(map[string]any)
	if op["state"] != "accepted" || op["task_id"] != "0193a1b2-0000-7000-8000-000000000001" {
		t.Errorf("record %v", op)
	}
}

// An unknown outcome is settled with operations resolve, after which the
// same --operation-id behaves as the resolution says.
func TestResolveAfterAnUnknownOutcome(t *testing.T) {
	fail := true
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, createdTask)
	})
	env := a.env(t)
	args := append(remesh, "--operation-id", "op-u")
	if r := runEnv(t, env, args...); r.code != 10 {
		t.Fatalf("exit %d, want 10", r.code)
	}
	if r := runEnv(t, env, args...); r.code != 10 || len(a.requests()) != 1 {
		t.Fatalf("a rerun before resolving: exit %d after %d requests; want 10 after 1", r.code, len(a.requests()))
	}
	r := runEnv(t, env, "operations", "list", "--state", "unknown", "--format", "json")
	ops := r.envelope(t)["result"].(map[string]any)["operations"].([]any)
	if r.code != 0 || len(ops) != 1 || ops[0].(map[string]any)["operation_id"] != "op-u" {
		t.Fatalf("operations list: exit %d %v", r.code, ops)
	}

	if r := runEnv(t, env, "operations", "resolve", "op-u", "--not-created", "--format", "json"); r.code != 0 {
		t.Fatalf("resolve: exit %d %s", r.code, r.stdout)
	}
	fail = false
	if r := runEnv(t, env, args...); r.code != 0 || len(a.requests()) != 2 {
		t.Fatalf("after --not-created: exit %d after %d requests; want 0 after 2", r.code, len(a.requests()))
	}
}

// A sandboxed shell may read the configuration directory but not write it.
// MESHY_STATE_DIR, or DSH_MESHY_STATE_DIR from a host app, names a writable
// directory for the operations journal: a create records its operation
// there, and meshy operations reads it from there. Without either the create
// sends nothing, since its operation could not be recorded.
func TestStateDirHoldsTheJournal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory is not enforced on Windows")
	}
	for _, name := range []string{"MESHY_STATE_DIR", "DSH_MESHY_STATE_DIR", ""} {
		t.Run(fmt.Sprintf("state dir %q", name), func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, createdTask)
			})
			env := a.env(t)
			state := t.TempDir()
			if name != "" {
				env[name] = state
			}
			config := env["MESHY_CONFIG_DIR"]
			if err := os.Chmod(config, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(config, 0o700) })

			r := runEnv(t, env, append(remesh, "--operation-id", "op-host")...)
			if name == "" {
				if r.code != output.ExitLocalIO || len(a.requests()) != 0 {
					t.Errorf("exit %d after %d requests; want local_io and nothing sent\n%s", r.code, len(a.requests()), r.stdout)
				}
				return
			}
			if r.code != 0 || len(a.requests()) != 1 {
				t.Fatalf("exit %d after %d requests; want the create sent\n%s", r.code, len(a.requests()), r.stdout)
			}
			if entries, err := os.ReadDir(filepath.Join(state, "operations")); err != nil || len(entries) == 0 {
				t.Errorf("journal in %s: %v, %v; want the record there", state, entries, err)
			}
			r = runEnv(t, env, "operations", "show", "op-host", "--format", "json")
			op, _ := field(r.envelope(t), "result.operation").(map[string]any)
			if r.code != 0 || op["state"] != "accepted" {
				t.Errorf("operations show: exit %d, record %v", r.code, op)
			}
		})
	}
}

func TestResolveUsage(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir()}
	for _, args := range [][]string{
		{"operations", "resolve", "op"},
		{"operations", "resolve", "op", "--task-id", "t", "--not-created"},
		{"operations", "resolve", "op", "--task-id", " "},
		{"operations", "list", "--state", "done"},
	} {
		if r := runEnv(t, env, append(args, "--format", "json")...); r.code != 2 {
			t.Errorf("%v: exit %d, want 2", args, r.code)
		}
	}
	if r := runEnv(t, env, "operations", "show", "op-none", "--format", "json"); r.code != 5 {
		t.Errorf("show of a missing operation: exit %d, want 5", r.code)
	}
}

func TestDryRunGolden(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Error("request sent") })
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	r := runEnv(t, env, "retexture", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa",
		"--texture-prompt", "weathered bronze", "--texture-model", "meshy-6", "--target-formats", "glb,fbx", "--enable-pbr",
		"--metadata", "user=alex", "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.stderr)
	}
	golden(t, "dry-run", r, env, a.srv.URL)
}

func TestReadGolden(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi/v2/tasks/0193a1b2-0000-7000-8000-000000000404" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"not_found","code":"route_not_found","message":"Not found","doc_url":null}`)
			return
		}
		io.WriteString(w, `{"data":[],"has_more":false}`)
	})
	env := a.env(t)
	r := runEnv(t, env, "tasks", "list", "--page-size", "5", "--sort-by", "+created_at", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.stderr)
	}
	golden(t, "tasks-list", r, env, a.srv.URL)
	r = runEnv(t, env, "tasks", "get", "0193a1b2-0000-7000-8000-000000000404", "--format", "json")
	if r.code != 5 {
		t.Errorf("exit %d, want 5", r.code)
	}
	golden(t, "route-not-found", r, env, a.srv.URL)
	want := []string{
		"GET /openapi/v2/tasks?page_size=5&sort_by=%2Bcreated_at",
		"GET /openapi/v2/tasks/0193a1b2-0000-7000-8000-000000000404",
	}
	if got := a.requests(); !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
}

func TestFlagValues(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Error("request sent") })
	env := a.env(t)
	body := func(args ...string) map[string]any {
		t.Helper()
		r := runEnv(t, env, append(args, "--dry-run", "--format", "json")...)
		if r.code != 0 {
			t.Fatalf("%v: exit %d %s", args, r.code, r.stdout)
		}
		return r.envelope(t)["result"].(map[string]any)["request"].(map[string]any)["body"].(map[string]any)
	}
	cases := map[string]struct {
		args  []string
		field string
		want  string
	}{
		"enum list, comma-separated": {[]string{"convert", "create", "--model-url", "https://assets.test/m.glb", "--target-formats", "glb,fbx"}, "target_formats", `["glb","fbx"]`},
		"enum list, repeated":        {[]string{"convert", "create", "--model-url", "https://assets.test/m.glb", "--target-formats", "glb", "--target-formats", "obj"}, "target_formats", `["glb","obj"]`},
		"list as a JSON array":       {[]string{"convert", "create", "--model-url", "https://assets.test/m.glb", "--target-formats", `["stl"]`}, "target_formats", `["stl"]`},
		"URL list keeps commas":      {[]string{"multi-image-to-3d", "create", "--image-urls", "data:image/png;base64,AAA", "--image-urls", "https://x/b.png"}, "image_urls", `["data:image/png;base64,AAA","https://x/b.png"]`},
		"integer list":               {[]string{"animations", "create", "--rig-task-id", "r", "--action-ids", "1,2"}, "action_ids", `[1,2]`},
		"boolean flag":               {[]string{"multi-image-to-3d", "create", "--image-urls", "https://assets.test/a.png", "--auto-size"}, "auto_size", `true`},
		"boolean false":              {[]string{"multi-image-to-3d", "create", "--image-urls", "https://assets.test/a.png", "--auto-size=false"}, "auto_size", `false`},
		"number":                     {[]string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--height-meters", "1.75"}, "height_meters", `1.75`},
		"object":                     {[]string{"animations", "create", "--rig-task-id", "r", "--action-id", "3", "--post-process", `{"operation_type":"change_fps","fps":24}`}, "post_process", `{"fps":24,"operation_type":"change_fps"}`},
		"string stays a string":      {[]string{"text-to-image", "create", "--ai-model", "nano-banana", "--prompt", "007"}, "prompt", `"007"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := json.Marshal(body(tc.args...)[tc.field])
			if string(got) != tc.want {
				t.Errorf("%s = %s, want %s", tc.field, got, tc.want)
			}
		})
	}
}

func TestFlagValueErrors(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir()}
	cases := map[string][]string{
		"a word for a number":       {"rigging", "create", "--model-url", "https://assets.test/m.glb", "--height-meters", "tall"},
		"bad JSON object":           {"animations", "create", "--rig-task-id", "r", "--post-process", "{"},
		"bad JSON array":            {"convert", "create", "--model-url", "https://assets.test/m.glb", "--target-formats", "[glb"},
		"text after a JSON object":  {"animations", "create", "--rig-task-id", "r", "--action-id", "3", "--post-process", `{"operation_type":"change_fps","fps":24}}`},
		"text after a JSON array":   {"convert", "create", "--model-url", "https://assets.test/m.glb", "--target-formats", `["glb"]]`},
		"two exclusive fields":      {"rigging", "create", "--model-url", "https://assets.test/m.glb", "--input-task-id", "t"},
		"both models to edit":       {"model-edit", "create", "--prompt", "taller", "--model-url", "https://assets.test/m.glb", "--input-task-id", "t"},
		"no input":                  {"image-to-3d", "create", "--texture-model", "meshy-7", "--dry-run"},
		"a blank input":             {"image-to-3d", "create", "--image-url", "", "--texture-model", "meshy-7", "--dry-run"},
		"an empty list of images":   {"multi-image-to-3d", "create", "--image-urls", "[]", "--texture-model", "meshy-7", "--dry-run"},
		"a prompt and no views":     {"retexture", "create", "--input-task-id", "t", "--texture-model", "meshy-7", "--texture-prompt", "a", "--multiview-image-urls", "[]", "--dry-run"},
		"two sizes to resize to":    {"resize", "create", "--input-task-id", "t", "--resize-height", "1", "--resize-longest-side", "2", "--dry-run"},
		"no size to resize to":      {"resize", "create", "--input-task-id", "t"},
		"missing argument":          {"tasks", "get"},
		"blank operation id":        {"remesh", "create", "--model-url", "https://assets.test/m.glb", "--operation-id", " "},
		"operation id with a space": {"remesh", "create", "--model-url", "https://assets.test/m.glb", "--operation-id", "draft batch"},
		"operation id like a flag":  {"remesh", "create", "--model-url", "https://assets.test/m.glb", "--operation-id=-batch"},
		"null for a number":         {"print", "analyze", "create", "--model-url", "https://assets.test/m.glb", "--intended-print-height-mm", "null"},
		"null for an integer":       {"animations", "create", "--rig-task-id", "r", "--action-id", "null"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			r := runEnv(t, env, append(args, "--format", "json")...)
			if r.code != 2 || r.envelope(t)["error"].(map[string]any)["code"] != "usage" {
				t.Errorf("exit %d: %s", r.code, r.stdout)
			}
		})
	}
}

// Command-level regression for media precedence: when input_task_id overrides
// an image input per the v2 contract, an oversized local image is skipped and
// omitted on both --dry-run and real creates; when active (no input_task_id,
// blank input_task_id, or non-shadowed texture_image_url), the 20 MB check
// still refuses with exit 2.
func TestCreateMediaPrecedenceShadowedAndActive(t *testing.T) {
	over := filepath.Join(t.TempDir(), "over20mb.png")
	if err := os.WriteFile(over, []byte("\x89PNG\r\n\x1a\n0000"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(over, 20_000_001); err != nil {
		t.Fatal(err)
	}

	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"0193a1b2-0000-7000-8000-000000000099","result":"0193a1b2-0000-7000-8000-000000000099"}`)
	})
	env := map[string]string{
		"MESHY_API_KEY":     "msy_test_key",
		"MESHY_BASE_URL_V2": a.srv.URL + "/openapi/v2",
		"MESHY_CATALOG":     "embedded",
		"MESHY_CONFIG_DIR":  t.TempDir(),
	}

	// Shadowed: dry-run and real create both succeed and omit reference_image_urls.
	for _, dry := range []bool{true, false} {
		args := []string{
			"image-to-image", "create",
			"--ai-model", "nano-banana-2",
			"--prompt", "make it look like clay",
			"--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa",
			"--reference-image-urls", over,
			"--format", "json",
		}
		if dry {
			args = append(args, "--dry-run")
		}
		r := runEnv(t, env, args...)
		if r.code != 0 {
			t.Fatalf("dry=%v: exit %d\n%s\n%s", dry, r.code, r.stdout, r.stderr)
		}
		if dry {
			if field(r.envelope(t), "result.request.body.reference_image_urls") != nil {
				t.Errorf("dry-run kept shadowed reference_image_urls: %s", r.stdout)
			}
		} else if len(a.got) != 1 || strings.Contains(a.got[0], "reference_image_urls") || !strings.Contains(a.got[0], `"input_task_id":"0193a1b2-0000-7000-8000-0000000000aa"`) {
			t.Errorf("POST requests = %v; want input_task_id without shadowed reference_image_urls", a.got)
		}
	}

	// Active: without input_task_id, blank input_task_id, or non-shadowed texture_image_url -> exit 2.
	for name, args := range map[string][]string{
		"image-to-image active reference": {"image-to-image", "create", "--ai-model", "nano-banana-2", "--prompt", "clay", "--reference-image-urls", over, "--dry-run"},
		"image-to-image blank task id":    {"image-to-image", "create", "--ai-model", "nano-banana-2", "--prompt", "clay", "--input-task-id", " ", "--reference-image-urls", over, "--dry-run"},
		"image-to-3d active texture":      {"image-to-3d", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--texture-image-url", over, "--dry-run"},
		"multi-image malformed null list": {"multi-image-to-3d", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--image-urls", "[null]", "--dry-run"},
		"multi-image malformed mixed":     {"multi-image-to-3d", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--image-urls", fmt.Sprintf("[%q,null]", over), "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runEnv(t, env, append(args, "--format", "json")...)
			if r.code != 2 || field(r.envelope(t), "error.code") != "usage" {
				t.Errorf("%s: exit %d, stdout %s; want exit 2 usage", name, r.code, r.stdout)
			}
		})
	}
}

// Legacy --operation-id replay compatibility for shadowed media fields:
// a journal entry recorded by an older CLI version (which hashed the unpruned
// body containing both input_task_id and the shadowed image input) must still
// replay without sending a second POST when invoked with the exact same flags,
// while any change to effective parameters, credential, resource, or shadowed
// value is still rejected as operation_conflict, and oversized shadowed local
// files are never read.
func TestShadowedMediaLegacyOperationReplay(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.png")
	smallBytes := []byte("\x89PNG\r\n\x1a\n0000")
	if err := os.WriteFile(small, smallBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	over := filepath.Join(dir, "huge.png")
	if err := os.WriteFile(over, smallBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(over, 20_000_001); err != nil {
		t.Fatal(err)
	}

	var posts int
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		posts++
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"0193a1b2-0000-7000-8000-000000000088","result":"0193a1b2-0000-7000-8000-000000000088"}`)
	})
	cfgDir := t.TempDir()
	baseURL := a.srv.URL + "/openapi/v2"
	env := map[string]string{
		"MESHY_API_KEY":     "msy_test_key",
		"MESHY_BASE_URL_V2": baseURL,
		"MESHY_CATALOG":     "embedded",
		"MESHY_CONFIG_DIR":  cfgDir,
	}

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	imgCmd := cat.Find([]string{"image-to-3d", "create"})
	if imgCmd == nil {
		t.Fatal("missing image-to-3d create")
	}

	legacyDigest := func(c *catalog.Command, body map[string]any) string {
		call, err := exec.BuildCall(c, catalog.Request{
			Path: map[string]string{}, Query: map[string]any{}, Header: map[string]any{}, Body: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(struct {
			Method string              `json:"method"`
			Path   string              `json:"path"`
			Query  string              `json:"query"`
			Header map[string][]string `json:"header"`
			Body   json.RawMessage     `json:"body"`
		}{call.Method, call.Path, call.Query.Encode(), map[string][]string{}, call.Body})
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}

	origin := credential.Origin(baseURL)
	credFP, verified := (credential.Credential{Kind: credential.APIKey, Secret: "msy_test_key", Source: credential.SourceEnv}).Identity(origin)
	if !verified {
		t.Fatal("expected verified credential identity")
	}
	store := &operations.Store{Root: filepath.Join(cfgDir, "operations"), PID: os.Getpid(), CLIVersion: "1.2.0"}
	seedLegacy := func(opID, taskID string, body map[string]any) {
		t.Helper()
		_, existing, err := store.Begin(opID, operations.Identity{
			Resource:              imgCmd.Name(),
			Endpoint:              imgCmd.HTTPPath,
			APIOrigin:             origin,
			CredentialFingerprint: credFP,
			CredentialVerified:    true,
			PayloadFingerprint:    legacyDigest(imgCmd, body),
		})
		if err != nil || existing {
			t.Fatalf("seed Begin(%s): existing=%v err=%v", opID, existing, err)
		}
		if _, err := store.Update(opID, operations.Patch{State: operations.Accepted, TaskID: taskID, HTTPStatus: http.StatusAccepted}); err != nil {
			t.Fatalf("seed Update(%s): %v", opID, err)
		}
	}

	const inputTID = "0193a1b2-0000-7000-8000-0000000000aa"
	const legacyTaskURL = "0193a1b2-0000-7000-8000-000000000077"
	const legacyTaskFile = "0193a1b2-0000-7000-8000-000000000078"

	// 1. Seed a legacy record with URL image_url, and one with inlined small local image_url.
	seedLegacy("legacy-url", legacyTaskURL, map[string]any{
		"input_task_id": inputTID,
		"image_url":     "https://example.com/photo.png",
	})
	seedLegacy("legacy-file", legacyTaskFile, map[string]any{
		"input_task_id": inputTID,
		"image_url":     "data:image/png;base64," + base64.StdEncoding.EncodeToString(smallBytes),
	})

	// Exact same flags replay without sending any POST.
	for name, tc := range map[string]struct {
		args   []string
		taskID string
	}{
		"legacy URL replay": {
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-url", "https://example.com/photo.png", "--format", "json"},
			legacyTaskURL,
		},
		"legacy local file replay": {
			[]string{"image-to-3d", "create", "--operation-id", "legacy-file", "--input-task-id", inputTID, "--image-url", small, "--format", "json"},
			legacyTaskFile,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := runEnv(t, env, tc.args...)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
			}
			envJSON := r.envelope(t)
			if field(envJSON, "result.submission.replayed") != true || field(envJSON, "result.submission.task_id") != tc.taskID {
				t.Fatalf("expected replay of %s, got: %s", tc.taskID, r.stdout)
			}
			if posts != 0 {
				t.Fatalf("expected 0 POSTs on replay, got %d", posts)
			}
		})
	}

	// Different effective parameter, different shadowed value, different credential,
	// different resource, or oversized shadowed file against existing record -> MUST conflict with 0 POSTs.
	for name, tc := range map[string]struct {
		extraEnv map[string]string
		args     []string
		conflict string
	}{
		"different input_task_id": {
			nil,
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000bb", "--image-url", "https://example.com/photo.png"},
			"payload",
		},
		"extra effective flag enable-pbr": {
			nil,
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-url", "https://example.com/photo.png", "--enable-pbr"},
			"payload",
		},
		"different shadowed image URL": {
			nil,
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-url", "https://example.com/other.png"},
			"payload",
		},
		"different credential": {
			map[string]string{"MESHY_API_KEY": "msy_other_key"},
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-url", "https://example.com/photo.png"},
			"credential",
		},
		"different resource": {
			nil,
			[]string{"multi-image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-urls", "https://example.com/photo.png"},
			"resource",
		},
		"oversized shadowed file on conflicting record does not read or submit": {
			nil,
			[]string{"image-to-3d", "create", "--operation-id", "legacy-url", "--input-task-id", inputTID, "--image-url", over},
			"payload",
		},
	} {
		t.Run("reject/"+name, func(t *testing.T) {
			runE := map[string]string{}
			for k, v := range env {
				runE[k] = v
			}
			for k, v := range tc.extraEnv {
				runE[k] = v
			}
			r := runEnv(t, runE, append(tc.args, "--format", "json")...)
			if r.code == 0 {
				t.Fatalf("expected operation_conflict, got exit 0:\n%s", r.stdout)
			}
			envJSON := r.envelope(t)
			if field(envJSON, "error.code") != string(output.CodeOperationConflict) {
				t.Fatalf("error.code = %v, want %s\n%s", field(envJSON, "error.code"), output.CodeOperationConflict, r.stdout)
			}
			if !strings.Contains(fmt.Sprint(field(envJSON, "result.conflict")), tc.conflict) {
				t.Fatalf("conflict = %v, want %s\n%s", field(envJSON, "result.conflict"), tc.conflict, r.stdout)
			}
			if posts != 0 {
				t.Fatalf("expected 0 POSTs on conflict, got %d", posts)
			}
		})
	}

	// Brand-new --operation-id with oversized shadowed local file still succeeds without reading the file and omits image_url.
	r := runEnv(t, env, "image-to-3d", "create", "--operation-id", "fresh-over", "--input-task-id", inputTID, "--image-url", over, "--format", "json")
	if r.code != 0 || posts != 1 {
		t.Fatalf("fresh-over: exit %d posts %d\n%s\n%s", r.code, posts, r.stdout, r.stderr)
	}
	if strings.Contains(a.got[0], "image_url") {
		t.Fatalf("fresh-over sent shadowed image_url: %s", a.got[0])
	}
}

func TestAPIPassthrough(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /openapi/v2/balance":
			io.WriteString(w, `{"balance":42}`)
		case "POST /openapi/v2/remesh":
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"type":"service_unavailable","code":"service_unavailable","message":"busy","doc_url":null}`)
		case "PATCH /openapi/v2/nope":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"not_found","code":"route_not_found","message":"Not found","doc_url":null}`)
		default:
			io.WriteString(w, "plain text")
		}
	})
	env := a.env(t)

	r := runEnv(t, env, "api", "get", "/openapi/v2/balance", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.stderr)
	}
	golden(t, "api-get", r, env, a.srv.URL)

	dataFile := filepath.Join(t.TempDir(), "body.json")
	os.WriteFile(dataFile, []byte(`{"model_url":"https://x/a.glb", "target_polycount": 1000}`), 0o600)
	r = runEnv(t, env, "api", "POST", "/v2/remesh", "--data", "@"+dataFile, "--format", "json")
	if r.code != 10 {
		t.Errorf("POST answered 503: exit %d, want 10 (it may have created a task)", r.code)
	}
	golden(t, "api-post-unknown", r, env, a.srv.URL)

	r = runEnv(t, env, "api", "PATCH", "/v2/nope", "--format", "json")
	if r.code != 5 || !strings.Contains(r.stdout, "check the method and path") {
		t.Errorf("exit %d %s", r.code, r.stdout)
	}
	r = runEnv(t, env, "api", "GET", "/v2/text?page_size=2&x=a%20b", "--format", "json")
	if r.code != 0 || r.envelope(t)["result"].(map[string]any)["body"] != "plain text" {
		t.Errorf("exit %d %s", r.code, r.stdout)
	}

	// A POST written without a response may have created a task.
	lost := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	lostEnv := lost.env(t)
	r = runEnv(t, lostEnv, "api", "POST", "/v2/remesh", "--data", `{"model_url":"https://x/a.glb"}`, "--format", "json")
	if r.code != 10 || len(lost.requests()) != 1 || r.envelope(t)["error"].(map[string]any)["code"] != "submission_unknown" {
		t.Errorf("POST without a response: exit %d after %d requests, want 10 after 1\n%s", r.code, len(lost.requests()), r.stdout)
	}
	// A GET without a response is a network failure.
	r = runEnv(t, lostEnv, "api", "GET", "/v2/balance", "--format", "json")
	if r.code != 7 {
		t.Errorf("GET without a response: exit %d, want 7", r.code)
	}

	want := []string{
		"GET /openapi/v2/balance",
		`POST /openapi/v2/remesh {"model_url":"https://x/a.glb", "target_polycount": 1000}`,
		"PATCH /openapi/v2/nope",
		"GET /openapi/v2/text?page_size=2&x=a%20b",
	}
	if got := a.requests(); !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
}

// A POST the API refused made nothing; one a proxy may have passed on
// before answering 408 or 499 may have created a task. A GET answered the
// same way made nothing either way.
func TestAPIOutcomeByStatus(t *testing.T) {
	for _, c := range []struct {
		method  string
		status  int
		code    int
		errCode string
	}{
		{"POST", 400, 4, "validation"},
		{"POST", 404, 5, "not_found"},
		{"POST", http.StatusRequestTimeout, 10, "submission_unknown"},
		{"POST", 499, 10, "submission_unknown"},
		{"GET", http.StatusRequestTimeout, 1, "server"},
		{"GET", 499, 1, "server"},
	} {
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(c.status) })
		args := []string{"api", c.method, "/v2/remesh", "--format", "json"}
		if c.method == "POST" {
			args = append(args, "--data", "{}")
		}
		r := runEnv(t, a.env(t), args...)
		if r.code != c.code || len(a.requests()) != 1 || r.envelope(t)["error"].(map[string]any)["code"] != c.errCode {
			t.Errorf("%s answered %d: exit %d after %d requests, want %d (%s)\n%s", c.method, c.status, r.code, len(a.requests()), c.code, c.errCode, r.stdout)
		}
	}
}

func TestAPIUsage(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Error("request sent") })
	env := a.env(t)
	for name, args := range map[string][]string{
		"unknown method":   {"api", "HEAD", "/v2/balance"},
		"not a v2 path":    {"api", "GET", "/v1/balance"},
		"absolute URL":     {"api", "GET", "https://evil.example/v2/balance"},
		"dot-dot segment":  {"api", "GET", "/v2/../v1/balance"},
		"invalid JSON":     {"api", "POST", "/v2/remesh", "--data", "{"},
		"missing argument": {"api", "GET"},
	} {
		t.Run(name, func(t *testing.T) {
			if r := runEnv(t, env, append(args, "--format", "json")...); r.code != 2 {
				t.Errorf("exit %d, want 2: %s", r.code, r.stdout)
			}
		})
	}
	if r := runEnv(t, env, "api", "POST", "/v2/remesh", "--data", "@"+filepath.Join(t.TempDir(), "missing.json"), "--format", "json"); r.code != 11 {
		t.Errorf("unreadable --data file: exit %d, want 11", r.code)
	}
}

// Every API operation whose response is not a stream has a command, as
// does tasks stream, which follows its events; and every flag the CLI adds
// to one is reserved in overlay/cli.yaml.
func TestGeneratedCommands(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "overlay", "cli.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reserved, _, err := build.Reserved(b)
	if err != nil {
		t.Fatal(err)
	}
	root := newRoot(&Invocation{}, apiCommands(cat)...)
	for i := range cat.Commands {
		c := &cat.Commands[i]
		found, _, err := root.Find(c.Path)
		stream := c.Response.Kind == catalog.ResponseStream && c.Name() != "tasks.stream"
		if stream {
			if err == nil && found != root && found.Name() == c.Path[len(c.Path)-1] {
				t.Errorf("%s: a stream got a generated command", c.Name())
			}
			continue
		}
		if err != nil || commandName(found) != c.Name() {
			t.Errorf("%s: no command (%v)", c.Name(), err)
			continue
		}
		params := map[string]bool{}
		for _, p := range c.Params {
			params[p.Name] = true
		}
		found.Flags().VisitAll(func(f *pflag.Flag) {
			if !params[f.Name] && !slices.Contains(reserved, f.Name) {
				t.Errorf("%s: flag --%s is not reserved under cli_flags in overlay/cli.yaml", c.Name(), f.Name)
			}
		})
	}
}

// The recovery of a create refused under --operation-id is a command that
// releases the id when run exactly as printed.
func TestRecoveryCommandRunsAsPrinted(t *testing.T) {
	refuse := true
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"rate_limited","code":"rate_limit_exceeded","message":"slow down","doc_url":null}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, createdTask)
	})
	env := a.env(t)
	args := append(slices.Clone(remesh), "--operation-id", "batch_2026.12-01")
	r := runEnv(t, env, args...)
	if r.code != 6 {
		t.Fatalf("exit %d, want 6", r.code)
	}
	command := r.envelope(t)["error"].(map[string]any)["recovery"].(map[string]any)["command"].(string)
	words := strings.Fields(command)
	if len(words) < 2 || words[0] != "meshy" {
		t.Fatalf("recovery command %q", command)
	}
	if r := runEnv(t, env, append(words[1:], "--format", "json")...); r.code != 0 {
		t.Fatalf("%s: exit %d\n%s", command, r.code, r.stdout)
	}
	refuse = false
	if r := runEnv(t, env, args...); r.code != 0 || len(a.requests()) != 2 {
		t.Errorf("after the release: exit %d after %d requests, want 0 after 2", r.code, len(a.requests()))
	}
}

// API commands take their credential from the stored-credential resolver:
// a stored login when MESHY_API_KEY is unset, and an explicit --profile
// that MESHY_API_KEY would override is refused.
func TestAPICommandsUseTheStoredCredential(t *testing.T) {
	var auths []string
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		if r.Method == "POST" {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, createdTask)
			return
		}
		io.WriteString(w, `{"balance":1}`)
	})
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	if r := runEnv(t, env, "auth", "login", "--with-key", "msy_stored_key_000000", "--format", "json"); r.code != 0 {
		t.Fatalf("auth login: exit %d %s", r.code, r.stdout)
	}
	if r := runEnv(t, env, "balance", "get", "--format", "json"); r.code != 0 || auths[len(auths)-1] != "Bearer msy_stored_key_000000" {
		t.Fatalf("balance get with the stored key: exit %d, sent %q", r.code, auths)
	}

	// The journal binds the create to the stored profile.
	if r := runEnv(t, env, append(slices.Clone(remesh), "--operation-id", "op-stored")...); r.code != 0 {
		t.Fatalf("create: exit %d %s", r.code, r.stdout)
	}
	r := runEnv(t, env, "operations", "show", "op-stored", "--format", "json")
	stored := r.envelope(t)["result"].(map[string]any)["operation"].(map[string]any)["credential_fingerprint"]
	env["MESHY_API_KEY"] = "msy_stored_key_000000"
	r = runEnv(t, env, append(slices.Clone(remesh), "--operation-id", "op-stored")...)
	if r.code != 2 || !strings.Contains(r.stdout, "credential") {
		t.Errorf("the same key from the environment is another credential source: exit %d %s (stored fingerprint %v)", r.code, r.stdout, stored)
	}

	// MESHY_API_KEY set and an explicit --profile: refused, nothing sent.
	n := len(auths)
	if r := runEnv(t, env, "balance", "get", "--profile", "default", "--format", "json"); r.code != 2 || len(auths) != n {
		t.Errorf("--profile overridden by MESHY_API_KEY: exit %d after %d new requests, want 2 after 0", r.code, len(auths)-n)
	}
}

// A run uses one API base from start to end, even when the stored login
// changes site while it runs.
func TestARunKeepsItsBase(t *testing.T) {
	base := "https://api.meshy.ai/openapi/v2"
	inv := &Invocation{Getenv: func(k string) string {
		if k == "MESHY_BASE_URL_V2" {
			return base
		}
		return ""
	}}
	x := newExecutor(inv)
	first, err := x.BaseURL()
	if err != nil {
		t.Fatal(err)
	}
	base = "https://api.meshy.cn/openapi/v2"
	if again, _ := x.BaseURL(); again != first {
		t.Errorf("the base moved from %s to %s within one run", first, again)
	}
}

// The list a POST through meshy api with an unknown outcome points at is
// read with the credential the POST used.
func TestAPIUnknownPostKeepsTheCredential(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	keyFile := filepath.Join(t.TempDir(), "meshy.env")
	os.WriteFile(keyFile, []byte("MESHY_API_KEY=msy_test_key\n"), 0o600)
	r := runEnv(t, env, "api", "POST", "/v2/remesh", "--data", "{}", "--api-key-file", keyFile, "--format", "json")
	if got, _ := field(r.envelope(t), "error.recovery.command").(string); r.code != 10 || !strings.HasPrefix(got, "meshy tasks list --base-url-v2 "+env["MESHY_BASE_URL_V2"]+" --api-key-file ") {
		t.Errorf("exit %d, recovery %q", r.code, got)
	}
	if hint, _ := field(r.envelope(t), "error.hint").(string); strings.Contains(hint, "MESHY_API_KEY") {
		t.Errorf("a POST with --api-key-file has the MESHY_API_KEY note: %q", hint)
	}
	// A key from MESHY_API_KEY rides in no flag: the hint says to keep it set.
	env["MESHY_API_KEY"] = "msy_test_key"
	r = runEnv(t, env, "api", "POST", "/v2/remesh", "--data", "{}", "--format", "json")
	if hint, _ := field(r.envelope(t), "error.hint").(string); r.code != 10 || !strings.HasPrefix(hint, "This request was sent with the API key in MESHY_API_KEY, which no flag carries") {
		t.Errorf("POST with MESHY_API_KEY: exit %d, hint %q", r.code, hint)
	}
}
