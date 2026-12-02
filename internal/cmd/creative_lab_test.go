package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const clTaskID = "0193d3c0-0000-7000-8000-0000000000c1"

// The Creative Lab commands are the nine products of the API reference,
// each stage with the six commands of a task source.
func TestCreativeLabCommandTree(t *testing.T) {
	root := newCreativeLabCommand()
	var products []string
	for _, p := range root.Commands() {
		products = append(products, p.Name())
	}
	want := []string{"brick-figure", "fidget-collapsible", "fidget-pixel", "figure", "fridge-magnet", "keycap", "keychain", "lamp", "vinyl-figure"}
	if !slices.Equal(products, want) {
		t.Errorf("products %q, want %q", products, want)
	}
	verbs := []string{"create", "delete", "download", "get", "list", "wait"}
	names := func(cmds []string) []string { slices.Sort(cmds); return cmds }
	for _, p := range root.Commands() {
		stages := map[string][]string{}
		for _, c := range p.Commands() {
			if c.HasSubCommands() {
				for _, v := range c.Commands() {
					stages[c.Name()] = append(stages[c.Name()], v.Name())
				}
			} else {
				stages[""] = append(stages[""], c.Name())
			}
		}
		wantStages := []string{"build", "prototype"}
		if p.Name() == "fidget-collapsible" {
			wantStages = []string{""}
		}
		got := slices.Sorted(func(yield func(string) bool) {
			for s := range stages {
				if !yield(s) {
					return
				}
			}
		})
		if !slices.Equal(got, wantStages) {
			t.Errorf("%s: stages %q, want %q", p.Name(), got, wantStages)
		}
		for s, cmds := range stages {
			if !slices.Equal(names(cmds), verbs) {
				t.Errorf("%s %s: commands %q, want %q", p.Name(), s, cmds, verbs)
			}
		}
	}
}

// clFiles serves a Creative Lab task's files.
func clFiles(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/f/model.glb":
			w.Write(glbFile)
		case "/f/thumb.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngFile)
		case "/f/lamp.stl", "/f/bundle.zip", "/f/model.zip":
			w.Write([]byte("solid lamp"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A build is sent to its stage's path, with the dotted flags merged into
// the objects --options and --model-format make; --wait reads the task
// from the same stage and -o saves its files, named after what they are.
func TestCreativeLabBuildCreateWaitsAndSaves(t *testing.T) {
	files := clFiles(t)
	task := `{"id":"` + clTaskID + `","status":"SUCCEEDED","progress":100,"name":"desk lamp",` +
		`"image_url":"https://f.test/f/model.glb",` +
		`"model_urls":{"lamp_stl":"https://f.test/f/lamp.stl","bundle_zip":"https://f.test/f/bundle.zip"},` +
		`"thumbnail_url":"https://f.test/f/thumb.png"}`
	task = strings.ReplaceAll(task, "https://f.test", files.URL)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer msy_test_key":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/creative-lab/lamp/v1/build":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"result":"`+clTaskID+`"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/openapi/creative-lab/lamp/v1/build/"+clTaskID:
			io.WriteString(w, task)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	})
	dir := outDir(t)
	r := runEnv(t, a.env(t), "creative-lab", "lamp", "build", "create", "--input-task-id", "proto-1",
		"--options", `{"diameter_mm":180,"include_result_json":false}`, "--include-result-json", "--model-format", "zip",
		"--name", "desk lamp", "--wait", "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	reqs := a.requests()
	if len(reqs) < 2 {
		t.Fatalf("requests %q", reqs)
	}
	body, ok := strings.CutPrefix(reqs[0], "POST /openapi/creative-lab/lamp/v1/build ")
	if !ok {
		t.Fatalf("first request %q", reqs[0])
	}
	var sent, want any
	json.Unmarshal([]byte(body), &sent)
	json.Unmarshal([]byte(`{"input_task_id":"proto-1","name":"desk lamp","options":{"diameter_mm":180,"include_result_json":true},"output":{"format":"zip"}}`), &want)
	if b1, b2 := mustJSON(sent), mustJSON(want); b1 != b2 {
		t.Errorf("body %s, want %s", b1, b2)
	}
	for _, req := range reqs[1:] {
		if !strings.HasPrefix(req, "GET /openapi/creative-lab/lamp/v1/build/"+clTaskID) {
			t.Errorf("waited with %q", req)
		}
	}
	env := r.envelope(t)
	if field(env, "result.submission.task_id") != clTaskID {
		t.Errorf("submission %v", field(env, "result.submission"))
	}
	got := savedNames(t, env)
	slices.Sort(got)
	if want := []string{"bundle.zip", "lamp.stl", "thumbnail.png"}; !slices.Equal(got, want) {
		t.Errorf("saved %q, want %q", got, want)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// get -o and download read the stage's task; the keychain's obj is a ZIP
// bundle, and what the task echoes back of the request (image_url, name)
// is not a file of the task.
func TestCreativeLabGetAndDownload(t *testing.T) {
	files := clFiles(t)
	task := strings.ReplaceAll(`{"id":"`+clTaskID+`","status":"SUCCEEDED","progress":100,"name":"tag",`+
		`"image_url":"https://f.test/f/thumb.png",`+
		`"model_urls":{"glb":"https://f.test/f/model.glb","obj":"https://f.test/f/model.zip"},`+
		`"thumbnail_url":"https://f.test/f/thumb.png"}`, "https://f.test", files.URL)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/openapi/creative-lab/keychain/v1/build/"+clTaskID {
			io.WriteString(w, task)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
	env := a.env(t)

	r := runEnv(t, env, "creative-lab", "keychain", "build", "download", clTaskID, "--list", "--format", "json")
	if r.code != 0 {
		t.Fatalf("--list: exit %d\n%s", r.code, r.stdout)
	}
	listed := map[string]string{}
	for _, f := range field(r.envelope(t), "result.files").([]any) {
		f := f.(map[string]any)
		listed[f["key"].(string)], _ = f["name"].(string)
	}
	want := map[string]string{"model_urls.glb": "model.glb", "model_urls.obj": "model.obj.zip", "thumbnail_url": "thumbnail.png"}
	if len(listed) != len(want) {
		t.Errorf("--list %v, want %v", listed, want)
	}
	for k, name := range want {
		if listed[k] != name {
			t.Errorf("--list %s = %q, want %q", k, listed[k], name)
		}
	}

	dir := outDir(t)
	r = runEnv(t, env, "creative-lab", "keychain", "build", "get", clTaskID, "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("get -o: exit %d\n%s", r.code, r.stdout)
	}
	if field(r.envelope(t), "result.task.id") != clTaskID {
		t.Errorf("get -o result %v", r.envelope(t)["result"])
	}
	if _, err := os.Stat(filepath.Join(dir, "model.glb")); err != nil {
		t.Errorf("get -o saved no model: %v", err)
	}
}

// delete cancels: it says so, sent to the stage's path.
func TestCreativeLabDeleteCancels(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/openapi/creative-lab/fidget-collapsible/v1/"+clTaskID {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
	r := runEnv(t, a.env(t), "creative-lab", "fidget-collapsible", "delete", clTaskID, "--format", "json")
	env := r.envelope(t)
	if r.code != 0 || field(env, "result.task_id") != clTaskID || field(env, "result.canceled") != true {
		t.Errorf("exit %d, result %v", r.code, env["result"])
	}
	if _, ok := env["result"].(map[string]any)["deleted"]; ok {
		t.Errorf("a cancel reports deleted: %v", env["result"])
	}
}

// A create whose outcome is unknown points at the list of its own stage,
// where a task created by it would be.
func TestCreativeLabUnknownCreateNamesItsList(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `<html>gateway</html>`)
	})
	r := runEnv(t, a.env(t), "creative-lab", "figure", "prototype", "create", "--image-url", "https://example.com/a.png", "--format", "json")
	env := r.envelope(t)
	if r.code != 10 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got := field(env, "error.recovery.command"); got != "meshy creative-lab figure prototype list" {
		t.Errorf("recovery command %v", got)
	}
	if hint, _ := field(env, "error.hint").(string); !strings.Contains(hint, "`meshy creative-lab figure prototype list`") {
		t.Errorf("hint %q", hint)
	}
}

// The help of a Creative Lab command does not send the reader to meshy
// schema, which has only the catalog's commands.
func TestCreativeLabHelp(t *testing.T) {
	r := runEnv(t, map[string]string{}, "creative-lab", "lamp", "build", "create", "--help")
	if r.code != 0 || strings.Contains(r.stdout, "meshy schema") || !strings.Contains(r.stdout, "--model-format") {
		t.Errorf("exit %d\n%s", r.code, r.stdout)
	}
	r = runEnv(t, map[string]string{}, "creative-lab", "fidget-collapsible", "create", "--image-url", "https://example.com/a.png", "--dry-run", "--format", "json")
	if got := field(r.envelope(t), "result.request.url"); got != "https://api.meshy.ai/openapi/creative-lab/fidget-collapsible/v1" {
		t.Errorf("dry-run url %v\n%s", got, r.stdout)
	}
}
