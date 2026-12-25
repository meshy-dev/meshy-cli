package cmd

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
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
		case "/f/thumb.png", "/f/concept.png":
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
	// A zip build has the bundle alone.
	task := `{"id":"` + clTaskID + `","type":"lamp-build","status":"SUCCEEDED","progress":100,"name":"desk lamp",` +
		`"model_urls":{"bundle_zip":"https://f.test/f/bundle.zip"}}`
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
	if want := []string{"bundle.zip"}; !slices.Equal(got, want) {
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
	list := "meshy creative-lab figure prototype list --base-url-v2 " + a.srv.URL + "/openapi/v2"
	if got := field(env, "error.recovery.command"); got != list {
		t.Errorf("recovery command %v, want %q", got, list)
	}
	if hint, _ := field(env, "error.hint").(string); !strings.Contains(hint, "`"+list+"`") {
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

// The files of each kind of Creative Lab task, as the API reference
// describes them, and the names -o gives them. A field outside the list
// of file fields (what the task echoes of the request) is not a file.
func TestCreativeLabAssets(t *testing.T) {
	for name, c := range map[string]struct {
		objZip   bool
		task     string
		want     map[string]string // key → file name
		objNeeds []string          // the files model_urls.obj needs beside it
	}{
		"prototype": {task: `{"id":"t","name":"n","image_url":"https://f/in.png","image_urls":["https://f/concept.png"]}`,
			want: map[string]string{"image_urls.0": "image_0"}},
		"keycap build": {task: `{"model_urls":{"glb":"https://f/k.glb","obj_zip":"https://f/k.zip"},"process_image_urls":{"head_design":"https://f/p.png"}}`,
			want: map[string]string{"model_urls.glb": "model.glb", "model_urls.obj_zip": "model.obj.zip", "process_image_urls.head_design": "process_image_urls_head_design"}},
		"lamp build, stl": {task: `{"model_urls":{"lamp_stl":"https://f/l.stl","base_stl":"https://f/b.stl"}}`,
			want: map[string]string{"model_urls.lamp_stl": "lamp.stl", "model_urls.base_stl": "base.stl"}},
		"fidget-pixel build": {task: `{"model_urls":{"3mf":"https://f/b.3mf"}}`,
			want: map[string]string{"model_urls.3mf": "model.3mf"}},
		"figure build": {task: `{"model_urls":{"glb":"https://f/m.glb","obj":"https://f/m.obj","mtl":"https://f/m.mtl"},` +
			`"texture_urls":[{"base_color":"https://f/texture_0.png"}],"texture_image_url":"https://f/ref.png",` +
			`"thumbnail_url":"https://f/th.png","alpha_thumbnail_url":"https://f/a.png","thumbnail_urls":{"front":"https://f/fr.png"}}`,
			want: map[string]string{"model_urls.glb": "model.glb", "model_urls.obj": "model.obj", "model_urls.mtl": "model.mtl",
				"texture_urls.0.base_color": "texture_0.png",
				"thumbnail_url":             "thumbnail.png", "alpha_thumbnail_url": "thumbnail_alpha.png", "thumbnail_urls.front": "thumbnail_front.png"},
			objNeeds: []string{"model_urls.mtl", "texture_urls.0.base_color"}},
		"keychain build": {objZip: true, task: `{"model_urls":{"glb":"https://f/m.glb","obj":"https://f/m.zip"}}`,
			want: map[string]string{"model_urls.glb": "model.glb", "model_urls.obj": "model.obj.zip"}},
	} {
		assets, err := clAssets(c.objZip)([]byte(c.task))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := map[string]string{}
		for _, a := range assets {
			got[a.Key] = a.Name
			if a.Key == "model_urls.obj" && c.objNeeds != nil && !slices.Equal(a.Needs, c.objNeeds) {
				t.Errorf("%s: model_urls.obj needs %v, want %v", name, a.Needs, c.objNeeds)
			}
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: files %v, want %v", name, got, c.want)
		}
		for k, n := range c.want {
			if got[k] != n {
				t.Errorf("%s: %s is %q, want %q", name, k, got[k], n)
			}
		}
	}
}

// get -o saves a prototype's concept image.
func TestCreativeLabPrototypeGetSavesTheImage(t *testing.T) {
	files := clFiles(t)
	task := `{"id":"` + clTaskID + `","type":"figure-prototype","status":"SUCCEEDED","progress":100,` +
		`"image_urls":["` + files.URL + `/f/concept.png"]}`
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/openapi/creative-lab/figure/v1/prototype/"+clTaskID {
			io.WriteString(w, task)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
	r := runEnv(t, a.env(t), "creative-lab", "figure", "prototype", "get", clTaskID, "-o", outDir(t), "--format", "json")
	if got := savedNames(t, r.envelope(t)); r.code != 0 || !slices.Equal(got, []string{"image_0.png"}) {
		t.Errorf("exit %d, saved %q\n%s", r.code, got, r.stdout)
	}
}

// list reads the stage's collection with the paging flags; a create
// missing a required flag, or giving it empty, sends nothing.
func TestCreativeLabListAndRequiredFlags(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/openapi/creative-lab/keycap/v1/prototype" {
			io.WriteString(w, `[{"id":"`+clTaskID+`","status":"SUCCEEDED"}]`)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
	env := a.env(t)
	r := runEnv(t, env, "creative-lab", "keycap", "prototype", "list", "--page-num", "2", "--page-size", "5", "--sort-by", "+created_at", "--format", "json")
	if r.code != 0 {
		t.Fatalf("list: exit %d\n%s", r.code, r.stdout)
	}
	if want := "GET /openapi/creative-lab/keycap/v1/prototype?page_num=2&page_size=5&sort_by=%2Bcreated_at"; a.requests()[0] != want {
		t.Errorf("list sent %q, want %q", a.requests()[0], want)
	}
	if list, _ := field(r.envelope(t), "result").([]any); len(list) != 1 {
		t.Errorf("list result %v", r.envelope(t)["result"])
	}

	for _, args := range [][]string{
		{"keycap", "build", "create", "--input-task-id", "p"},
		{"fidget-pixel", "prototype", "create", "--image-url", "https://example.com/a.png"},
		{"figure", "build", "create"},
		{"figure", "prototype", "create"},
		{"fidget-collapsible", "create"},
		{"figure", "prototype", "create", "--image-url="},
		{"figure", "build", "create", "--input-task-id", ""},
		{"keycap", "build", "create", "--input-task-id", "p", "--candidate-id", ""},
		{"fidget-pixel", "prototype", "create", "--image-url", "https://example.com/a.png", "--type="},
	} {
		for _, dry := range []bool{false, true} {
			words := append(append([]string{"creative-lab"}, args...), "--format", "json")
			if dry {
				words = append(words, "--dry-run")
			}
			before := len(a.requests())
			r := runEnv(t, env, words...)
			if r.code != 2 || len(a.requests()) != before {
				t.Errorf("%v (dry run %v): exit %d with %d requests sent, want exit 2 and none", args, dry, r.code, len(a.requests())-before)
			}
		}
	}
}

// The commands a recovery prints carry the flag that chose the credential:
// run as printed they read the account the create used.
func TestCreativeLabRecoveryKeepsTheCredential(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte("MESHY_API_KEY=msy_file_key\n"), 0o600)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		mine := r.Header.Get("Authorization") == "Bearer msy_file_key"
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `<html>gateway</html>`)
		case r.URL.Path == "/openapi/creative-lab/figure/v1/prototype" && mine:
			io.WriteString(w, `[{"id":"`+clTaskID+`","status":"PENDING"}]`)
		case r.URL.Path == "/openapi/creative-lab/figure/v1/prototype":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/openapi/creative-lab/figure/v1/prototype/"+clTaskID && mine:
			io.WriteString(w, `{"id":"`+clTaskID+`","status":"PENDING","progress":0}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	// The stored login, which a command without the flag falls back to, is
	// another account's.
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	if r := runEnv(t, env, "auth", "login", "--with-key", "msy_test_key", "--format", "json"); r.code != 0 {
		t.Fatalf("auth login: exit %d\n%s", r.code, r.stdout)
	}
	r := runEnv(t, env, "creative-lab", "figure", "prototype", "create", "--image-url", "https://example.com/a.png",
		"--api-key-file", keyFile, "--format", "json")
	if r.code != 10 {
		t.Fatalf("create: exit %d\n%s", r.code, r.stdout)
	}
	if hint, _ := field(r.envelope(t), "error.hint").(string); strings.Contains(hint, "MESHY_API_KEY") {
		t.Errorf("a create with --api-key-file has the MESHY_API_KEY note: %q", hint)
	}
	list := splitCommand(t, field(r.envelope(t), "error.recovery.command").(string))
	r = runEnv(t, env, append(list[1:], "--format", "json")...)
	if got, _ := field(r.envelope(t), "result").([]any); r.code != 0 || len(got) != 1 {
		t.Fatalf("%q: exit %d, result %v", list, r.code, r.envelope(t)["result"])
	}

	// A key from MESHY_API_KEY rides in no flag: the hint says to keep it
	// set, and the list printed finds the task only with it.
	withKey := maps.Clone(env)
	withKey["MESHY_API_KEY"] = "msy_file_key"
	create := []string{"creative-lab", "figure", "prototype", "create", "--image-url", "https://example.com/a.png", "--operation-id", "op-env-key", "--format", "json"}
	// The second run replays the unknown operation, with nothing sent.
	for range 2 {
		r = runEnv(t, withKey, create...)
		if hint, _ := field(r.envelope(t), "error.hint").(string); r.code != 10 || !strings.HasPrefix(hint, "This request was sent with the API key in MESHY_API_KEY, which no flag carries") {
			t.Fatalf("create with MESHY_API_KEY: exit %d, hint %q", r.code, hint)
		}
	}
	list = splitCommand(t, field(r.envelope(t), "error.recovery.command").(string))
	for _, c := range []struct {
		env  map[string]string
		want int
	}{{env, 0}, {withKey, 1}} {
		r = runEnv(t, c.env, append(list[1:], "--format", "json")...)
		if got, _ := field(r.envelope(t), "result").([]any); r.code != 0 || len(got) != c.want {
			t.Errorf("%q with MESHY_API_KEY %q: exit %d, %d tasks, want %d", list, c.env["MESHY_API_KEY"], r.code, len(got), c.want)
		}
	}

	r = runEnv(t, env, "creative-lab", "figure", "prototype", "wait", clTaskID, "--timeout", "0", "--api-key-file", keyFile, "--format", "json")
	if r.code != 8 {
		t.Fatalf("wait: exit %d\n%s", r.code, r.stdout)
	}
	for _, path := range []string{"error.recovery.command", "result.next.get", "result.next.wait"} {
		words := splitCommand(t, field(r.envelope(t), path).(string))
		if !slices.Contains(words, "--api-key-file") {
			t.Errorf("%s %q has no --api-key-file", path, words)
		}
	}
	words := splitCommand(t, field(r.envelope(t), "result.next.get").(string))
	if r = runEnv(t, env, append(words[1:], "--format", "json")...); r.code != 0 {
		t.Errorf("%q: exit %d\n%s", words, r.code, r.stdout)
	}
}

// The Creative Lab API refuses a login's token (403 scope_not_granted: only
// the v2 API honors its permissions). The error says to run the command
// again with an API key in MESHY_API_KEY on the same site, without --profile
// (refused next to it), with a use_api_key recovery; for a host app's
// token, MESHY_API_KEY, which takes precedence over it. A key limited to
// some permissions is told to use one with full access. A 403 that names no
// cause keeps its plain error, and the v2 API's keep their own.
func TestCreativeLabRefusesALoginAndSaysToUseAKey(t *testing.T) {
	const (
		refused = `{"message":"This credential is limited to some permissions, which only API v2 (/openapi/v2) honors","code":"scope_not_granted"}`
		banned  = `{"message":"Account is banned"}`
		site    = "The Creative Lab API takes an API key, not a sign-in: run the command again with MESHY_API_KEY=<msy_...> set, keeping MESHY_BASE_URL_V2 set to this API base"
		fullKey = "This API key is limited to some permissions, and the Creative Lab API takes a key with full access: run the command again with one (https://www.meshy.ai/developers/keys)."
		hostKey = "The Creative Lab API takes an API key, not a sign-in: run the command again with MESHY_API_KEY=<msy_...> set, which takes precedence over the host app's credential."
	)
	login := func(e authEnv) { oauthLogin(t.Context(), t, e, "default", "login-1", "user-1") }
	create := []string{"creative-lab", "figure", "prototype", "create", "--image-url", "https://example.com/a.png"}
	for name, c := range map[string]struct {
		env  func(e authEnv)
		args []string
		body string // the 403's body; "" is refused
		hint string
		// The class and recovery; "" is auth and use_api_key.
		code   output.Code
		action string
	}{
		"a stored login":                 {env: login, args: create, hint: site + "."},
		"a stored login under --profile": {env: login, args: append(slices.Clone(create), "--profile", "default"), hint: site + ", without --profile."},
		"a stored login, a stage's get":  {env: login, args: []string{"creative-lab", "figure", "prototype", "get", clTaskID}, hint: site + "."},
		"a stored login, a stage's wait": {env: login, args: []string{"creative-lab", "figure", "prototype", "wait", clTaskID}, hint: site + "."},
		"a host app's login":             {env: func(e authEnv) { e["DSH_MESHY_CREDENTIAL"] = "aaa.bbb.ccc" }, args: create, hint: hostKey},
		"a stored login, another 403":    {env: login, args: create, body: banned, code: output.CodeServer, action: "none"},
		"an API key":                     {env: func(e authEnv) { e["MESHY_API_KEY"] = "msy_test_key" }, args: create, hint: fullKey, action: "none"},
		"a stored login, a v2 403": {env: login, args: []string{"tasks", "get", taskID}, code: output.CodeCredit, action: "none",
			hint: "The account's plan does not cover this request: it needs a higher plan, and credits do not lift that (plans: https://www.meshy.ai/pricing)."},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				switch {
				case c.body != "":
					io.WriteString(w, c.body)
				case strings.HasPrefix(r.URL.Path, "/openapi/v2/"):
					io.WriteString(w, `{"type":"forbidden","code":"plan_upgrade_required","message":"upgrade your plan"}`)
				default:
					io.WriteString(w, refused)
				}
			})
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			c.env(e)
			r, env := e.run(t, c.args...)
			code, action := cmp.Or(c.code, output.CodeAuth), cmp.Or(c.action, "use_api_key")
			if r.code != output.ExitCode(code) || field(env, "error.code") != string(code) || field(env, "error.http_status") != 403.0 {
				t.Fatalf("exit %d, error %v; want %s, 403", r.code, field(env, "error"), code)
			}
			if c.hint == "" {
				if rec, hint := field(env, "error.recovery"), field(env, "error.hint"); rec != nil || hint != nil {
					t.Errorf("recovery %v, hint %v; want neither", rec, hint)
				}
				return
			}
			if action == "none" {
				action = ""
			}
			checkRecovery(t, r, env, recoveryOf{exit: output.ExitCode(code), hint: c.hint, action: action})
			if hint, _ := field(env, "error.hint").(string); hint != c.hint {
				t.Errorf("error.hint\n got %q\nwant %q", hint, c.hint)
			}
		})
	}
}

// An image that a team's IP Filtering refuses is an input to change, not a
// server fault, though Creative Lab's 403 for it has a message and no code.
// A 403 there with another message, and the same message from the v2 API,
// stay server errors.
func TestCreativeLabRefusesAnImage(t *testing.T) {
	const hint = "Your team has IP Filtering turned on, and Meshy flagged the image, or the task's image, for third-party intellectual property: start again from an image you have the rights to use."
	create := []string{"creative-lab", "figure", "prototype", "create", "--image-url", "https://example.com/a.png"}
	build := []string{"creative-lab", "figure", "build", "create", "--input-task-id", clTaskID}
	get := []string{"creative-lab", "figure", "prototype", "get", clTaskID}
	for name, c := range map[string]struct {
		args    []string
		message string
		code    output.Code
	}{
		"a create":                     {create, "Content flagged for intellectual property violation", output.CodeValidation},
		"a create, with what it saw":   {create, "Content flagged for intellectual property violation (a character)", output.CodeValidation},
		"a create without stages":      {[]string{"creative-lab", "fidget-collapsible", "create", "--image-url", "https://example.com/a.png"}, "Content flagged for intellectual property violation", output.CodeValidation},
		"a build of a flagged task":    {build, "prohibited content", output.CodeValidation},
		"a get":                        {get, "prohibited content", output.CodeValidation},
		"a get, the other message":     {get, "intellectual property content", output.CodeValidation},
		"a wait":                       {[]string{"creative-lab", "figure", "prototype", "wait", clTaskID}, "prohibited content", output.CodeValidation},
		"a download":                   {[]string{"creative-lab", "figure", "prototype", "download", clTaskID, "-o", "figure/"}, "prohibited content", output.CodeValidation},
		"a create by a banned account": {create, "Account is banned", output.CodeServer},
		"a get by a banned account":    {get, "Account is banned", output.CodeServer},
		"the message from the v2 API":  {[]string{"tasks", "get", taskID}, "prohibited content", output.CodeServer},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]string{"message": c.message})
			})
			t.Chdir(t.TempDir())
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			e["MESHY_API_KEY"] = "msy_test_key"
			r, env := e.run(t, c.args...)
			if r.code != output.ExitCode(c.code) || field(env, "error.code") != string(c.code) || field(env, "error.http_status") != 403.0 {
				t.Fatalf("exit %d, error %v; want %s, 403", r.code, field(env, "error"), c.code)
			}
			var want any
			if c.code == output.CodeValidation {
				want = hint
			}
			if got := field(env, "error.hint"); got != want {
				t.Errorf("error.hint\n got %v\nwant %v", got, want)
			}
			if rec := field(env, "error.recovery"); rec != nil {
				t.Errorf("recovery %v, want none", rec)
			}
			if msg, _ := field(env, "error.message").(string); !strings.Contains(msg, c.message) {
				t.Errorf("error.message %q does not carry the API's %q", msg, c.message)
			}
		})
	}
}

// The Creative Lab refusal of a login works as written on the same site:
// the key in MESHY_API_KEY, the command run without --profile. The stored
// login and the active profile stay as they were.
func TestCreativeLabKeyHintWorksAsWritten(t *testing.T) {
	const key = "msy_creative_lab_key"
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"message":"This credential is limited to some permissions, which only API v2 (/openapi/v2) honors","code":"scope_not_granted"}`)
			return
		}
		io.WriteString(w, `{"id":"`+clTaskID+`","status":"PENDING","progress":0}`)
	})
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	oauthLogin(t.Context(), t, e, "work", "login-1", "user-1")
	get := []string{"creative-lab", "figure", "prototype", "get", clTaskID}
	if r, env := e.run(t, append(slices.Clone(get), "--profile", "work")...); r.code != output.ExitAuth || field(env, "error.recovery.action") != "use_api_key" {
		t.Fatalf("with the login: exit %d, error %v", r.code, field(env, "error"))
	}
	withKey := maps.Clone(e)
	withKey["MESHY_API_KEY"] = key
	if r, env := withKey.run(t, get...); r.code != 0 {
		t.Errorf("MESHY_API_KEY, without --profile: exit %d, error %v", r.code, field(env, "error"))
	}
	if r, env := e.run(t, "auth", "status"); r.code != 0 || field(env, "result.profile") != "work" || field(env, "result.kind") != "oauth" {
		t.Errorf("auth status: exit %d, result %v; want the login, still active", r.code, field(env, "result"))
	}
}
