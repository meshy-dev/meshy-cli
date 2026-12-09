package cmd

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const fileTaskID = "0193d3c0-0000-7000-8000-0000000000f1"

var glbFile = append([]byte("glTF"), 2, 0, 0, 0, 9, 9)

// pngFile is a 1x1 PNG.
var pngFile, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR4nGNgAAAAAgABSK+kcQAAAABJRU5ErkJggg==")

// fileHost serves a task's files and records the headers each request
// carried.
type fileHost struct {
	srv     *httptest.Server
	mu      sync.Mutex
	failing map[string]int // path → status to answer with
	auth    []string       // Authorization of every request
}

func newFileHost(t *testing.T) *fileHost {
	h := &fileHost{failing: map[string]int{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.auth = append(h.auth, r.Header.Get("Authorization"))
		status := h.failing[r.URL.Path]
		h.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		switch r.URL.Path {
		case "/f/model.glb", "/f/rigged.glb":
			w.Write(glbFile)
		case "/f/rigged.fbx":
			w.Write([]byte("Kaydara FBX Binary"))
		case "/f/preview.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngFile)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fileHost) fail(path string, status int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failing[path] = status
}

func (h *fileHost) credentialsSeen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.auth), func(s string) bool { return s == "" })
}

func (h *fileHost) task(status, typ, output string) string {
	return `{"id":"` + fileTaskID + `","type":"` + typ + `","status":"` + status + `","progress":100,"output":` +
		strings.ReplaceAll(output, "https://f.test", h.srv.URL) + `}`
}

const modelOutput = `{"model_urls":{"glb":"https://f.test/f/model.glb"},"thumbnail_url":"https://f.test/f/preview.png"}`

// taskAPI answers GET /v2/tasks/{id} with *task and records requests.
func taskAPI(t *testing.T, task *string) *api {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer msy_test_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID {
			io.WriteString(w, *task)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
}

// outDir is an output directory whose path has a space and CJK
// characters, as Windows user folders often do.
func outDir(t *testing.T) string { return filepath.Join(t.TempDir(), "out dir", "模型") }

func savedNames(t *testing.T, env map[string]any) []string {
	t.Helper()
	var names []string
	files, _ := field(env, "result.downloads.files").([]any)
	for _, f := range files {
		f := f.(map[string]any)
		if f["status"] == "written" {
			if _, err := os.Stat(f["path"].(string)); err != nil {
				t.Errorf("%s is listed but not on disk", f["path"])
			}
		}
		names = append(names, filepath.Base(f["path"].(string)))
	}
	return names
}

func TestTasksGetSavesTheFiles(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "image-to-3d", modelOutput)
	a := taskAPI(t, &task)
	dir := outDir(t)
	r := runEnv(t, a.env(t), "tasks", "get", fileTaskID, "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	env := r.envelope(t)
	if field(env, "result.task.id") != fileTaskID || field(env, "result.downloads.state") != "completed" {
		t.Errorf("result = %v", env["result"])
	}
	if got := savedNames(t, env); !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("saved %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
		t.Errorf("no sidecar: %v", err)
	}
	// The API got the key; the file host got no credential.
	if seen := h.credentialsSeen(); len(seen) > 0 {
		t.Errorf("the file host saw credentials %q", seen)
	}
}

func TestTasksGetOfARunningTaskSavesNothing(t *testing.T) {
	h := newFileHost(t)
	task := h.task("IN_PROGRESS", "image-to-3d", "null")
	a := taskAPI(t, &task)
	dir := outDir(t)
	r := runEnv(t, a.env(t), "tasks", "get", fileTaskID, "-o", dir, "--format", "json")
	env := r.envelope(t)
	if r.code != 0 || field(env, "result.downloads.state") != "not_ready" {
		t.Fatalf("exit %d, result %v", r.code, env["result"])
	}
	if w := env["warnings"].([]any); len(w) != 1 || w[0].(map[string]any)["code"] != "task_not_ready" {
		t.Errorf("warnings = %v", w)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the output directory was created")
	}
}

// A transfer that fails after the task SUCCEEDED keeps the task and the
// file saved, and its recovery command, run as printed, finishes the job.
func TestTasksWaitSaveFailureAndItsRecovery(t *testing.T) {
	h := newFileHost(t)
	h.fail("/f/preview.png", http.StatusServiceUnavailable)
	task := h.task("SUCCEEDED", "image-to-3d", modelOutput)
	a := taskAPI(t, &task)
	envVars := a.env(t)
	dir := outDir(t)
	r := runEnv(t, envVars, "tasks", "wait", fileTaskID, "-o", dir, "--format", "json")
	if r.code != 7 {
		t.Fatalf("exit %d, want 7 (the host's 503)\n%s", r.code, r.stdout)
	}
	env := r.envelope(t)
	if field(env, "result.task_id") != fileTaskID || field(env, "result.task.status") != "SUCCEEDED" ||
		field(env, "result.downloads.state") != "partial" || field(env, "error.http_status") != 503.0 {
		t.Errorf("envelope = %v", env)
	}
	if got := savedNames(t, env); !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("files = %q", got)
	}
	command := field(env, "error.recovery.command").(string)
	words := splitCommand(t, command)
	if len(words) < 5 || !slices.Equal(words[:4], []string{"meshy", "tasks", "get", fileTaskID}) {
		t.Fatalf("recovery command %q", command)
	}

	h.fail("/f/preview.png", 0)
	r = runEnv(t, envVars, append(words[1:], "--format", "json")...)
	if r.code != 0 || field(r.envelope(t), "result.downloads.state") != "completed" {
		t.Fatalf("%s: exit %d\n%s", command, r.code, r.stdout)
	}
}

// splitCommand splits a command line the way the shell ShellWord writes for
// would: single quotes take everything literally; inside them a POSIX shell
// writes a quote as '\” and PowerShell doubles it (PowerShell also takes
// the typographic single quotes for quotes).
func splitCommand(t *testing.T, s string) []string {
	t.Helper()
	isQuote := func(r rune) bool {
		if filepath.Separator == '\\' {
			return r == '\'' || r == '\u2018' || r == '\u2019' || r == '\u201a' || r == '\u201b'
		}
		return r == '\''
	}
	rs := []rune(s)
	var words []string
	var cur strings.Builder
	quoted, started := false, false
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == ' ' && !quoted:
			if started {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		case isQuote(r) && quoted && filepath.Separator == '\\' && i+1 < len(rs) && rs[i+1] == r:
			cur.WriteRune(r)
			i++
		case r == '\'' && quoted && filepath.Separator == '/' && strings.HasPrefix(string(rs[i:]), `'\''`):
			cur.WriteByte('\'')
			i += 3
		case isQuote(r):
			quoted, started = !quoted, true
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started {
		words = append(words, cur.String())
	}
	return words
}

// A local model goes out inline, and --wait -o saves what the task made.
func TestCreateWithALocalFileWaitsAndSaves(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "rig", `{"rigged_character_glb_url":"https://f.test/f/rigged.glb","rigged_character_fbx_url":"https://f.test/f/rigged.fbx"}`)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/rigging":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, strings.Replace(task, `"SUCCEEDED"`, `"PENDING"`, 1))
		case r.Method == http.MethodGet:
			io.WriteString(w, task)
		}
	})
	model := filepath.Join(t.TempDir(), "my models", "角色.glb")
	os.MkdirAll(filepath.Dir(model), 0o755)
	os.WriteFile(model, glbFile, 0o644)
	dir := outDir(t)
	r := runEnv(t, a.env(t), "rigging", "create", "--model-url", model, "--wait", "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	var posted map[string]any
	if reqs := a.requests(); len(reqs) == 0 || !strings.HasPrefix(reqs[0], "POST /openapi/v2/rigging ") {
		t.Fatalf("requests %q", reqs)
	} else {
		json.Unmarshal([]byte(strings.TrimPrefix(reqs[0], "POST /openapi/v2/rigging ")), &posted)
	}
	if want := "data:model/gltf-binary;base64," + base64.StdEncoding.EncodeToString(glbFile); posted["model_url"] != want {
		t.Errorf("model_url = %.60v, want %.60s", posted["model_url"], want)
	}
	env := r.envelope(t)
	if got := savedNames(t, env); !slices.Equal(got, []string{"rigged_character.glb"}) {
		t.Errorf("saved %q", got)
	}
	if field(env, "result.submission.task_id") != fileTaskID {
		t.Errorf("submission = %v", field(env, "result.submission"))
	}
}

func TestCreateRefusesABadOutputBeforeSending(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("sent %s %s", r.Method, r.URL.Path) })
	env := a.env(t)
	taken := filepath.Join(t.TempDir(), "taken.glb")
	os.WriteFile(taken, nil, 0o644)
	cases := map[string]struct {
		args []string
		code int
		want string
	}{
		"-o without --wait":       {[]string{"-o", t.TempDir()}, 2, "-o needs --wait"},
		"a file that exists":      {[]string{"--wait", "-o", taken}, 11, "nothing was submitted"},
		"outside the workspace":   {[]string{"--wait", "-o", filepath.Join(t.TempDir(), "out"), "--workspace", t.TempDir()}, 11, "outside"},
		"a local file that isn't": {[]string{"--model-url", filepath.Join(t.TempDir(), "gone.glb")}, 2, "no file"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"rigging", "create", "--format", "json"}, c.args...)
			if !slices.Contains(args, "--model-url") {
				args = append(args, "--model-url", "https://h.test/m.glb")
			}
			r := runEnv(t, env, args...)
			if r.code != c.code || !strings.Contains(r.stdout, c.want) {
				t.Errorf("exit %d, want %d with %q\n%s", r.code, c.code, c.want, r.stdout)
			}
		})
	}
}

func TestDryRunNamesTheLocalFile(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Error("request sent") })
	photo := filepath.Join(t.TempDir(), "照片 1.png")
	os.WriteFile(photo, pngFile, 0o644)
	r := runEnv(t, a.env(t), "image-to-3d", "create", "--image-url", photo, "--texture-model", "meshy-7", "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	got := field(r.envelope(t), "result.request.body.image_url")
	want := "data:image/png;base64,<" + strconv.Itoa(len(pngFile)) + " bytes of " + photo + ">"
	if got != want {
		t.Errorf("image_url = %v, want %s", got, want)
	}
}

// F5: a local video for video-to-motion is sent inline, as a local model
// is, and a path with no file is refused before anything is sent.
func TestLocalVideo(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"result":"0193b2c4-0000-7000-8000-00000000f5f5"}`)
	})
	clip := filepath.Join(t.TempDir(), "clip 1.mp4")
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	os.WriteFile(clip, mp4, 0o644)
	r := runEnv(t, a.env(t), "video-to-motion", "create", "--video-url", clip, "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got, want := field(r.envelope(t), "result.request.body.video_url"), "data:video/mp4;base64,<"+strconv.Itoa(len(mp4))+" bytes of "+clip+">"; got != want {
		t.Errorf("video_url = %v, want %s", got, want)
	}
	r = runEnv(t, a.env(t), "video-to-motion", "create", "--video-url", filepath.Join(t.TempDir(), "gone.mp4"), "--format", "json")
	if r.code != 2 || !strings.Contains(r.stdout, "--video-url: no file") {
		t.Errorf("a missing video: exit %d\n%s", r.code, r.stdout)
	}
	if reqs := a.requests(); len(reqs) != 0 {
		t.Fatalf("sent by a dry run or a missing file: %q", reqs)
	}

	r = runEnv(t, a.env(t), "video-to-motion", "create", "--video-url", clip, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	reqs := a.requests()
	if len(reqs) != 1 || !strings.HasPrefix(reqs[0], "POST /openapi/v2/video-to-motion ") {
		t.Fatalf("requests %q", reqs)
	}
	var posted map[string]any
	json.Unmarshal([]byte(strings.TrimPrefix(reqs[0], "POST /openapi/v2/video-to-motion ")), &posted)
	if want := "data:video/mp4;base64,AAAAGGZ0eXBtcDQyAAAAAG1wNDJpc29t"; posted["video_url"] != want {
		t.Errorf("video_url = %v, want %s", posted["video_url"], want)
	}
}

func TestDownloadCommand(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "image-to-3d", modelOutput)
	a := taskAPI(t, &task)
	env := a.env(t)

	r := runEnv(t, env, "download", fileTaskID, "--list", "--format", "json")
	if r.code != 0 {
		t.Fatalf("--list: exit %d\n%s", r.code, r.stdout)
	}
	var keys []string
	for _, f := range field(r.envelope(t), "result.files").([]any) {
		keys = append(keys, f.(map[string]any)["key"].(string))
	}
	if !slices.Equal(keys, []string{"model_urls.glb", "thumbnail_url"}) {
		t.Errorf("--list keys = %q", keys)
	}

	dir := outDir(t)
	r = runEnv(t, env, "download", fileTaskID, "-o", dir, "--asset", "model_urls.glb", "--format", "json")
	if got := savedNames(t, r.envelope(t)); r.code != 0 || !slices.Equal(got, []string{"model.glb"}) {
		t.Fatalf("--asset: exit %d, saved %q\n%s", r.code, got, r.stdout)
	}
	// The same download again replaces what it saved.
	if r = runEnv(t, env, "download", fileTaskID, "-o", dir, "--asset", "model_urls.glb", "--format", "json"); r.code != 0 {
		t.Errorf("again: exit %d\n%s", r.code, r.stdout)
	}

	for status, code := range map[string]int{"IN_PROGRESS": 8, "FAILED": 1} {
		task = h.task(status, "image-to-3d", "null")
		r = runEnv(t, env, "download", fileTaskID, "-o", outDir(t), "--format", "json")
		if r.code != code || field(r.envelope(t), "result.status") != status {
			t.Errorf("%s: exit %d, want %d\n%s", status, r.code, code, r.stdout)
		}
	}
	if r = runEnv(t, env, "download", fileTaskID, "--format", "json"); r.code != 2 {
		t.Errorf("without -o: exit %d, want 2", r.code)
	}
}

func TestHelpShowsHintBillingAndLocalFiles(t *testing.T) {
	r := runEnv(t, map[string]string{}, "rigging", "create", "--help")
	for _, want := range []string{"remesh create first", "Billing: may spend credits", "Local files: --model-url also takes a local file path", "A local file path works too"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("rigging create --help lacks %q", want)
		}
	}
	if r := runEnv(t, map[string]string{}, "print", "analyze", "create", "--help"); !strings.Contains(r.stdout, "Billing: spends no credits") {
		t.Errorf("print analyze create --help: %s", r.stdout)
	}

	r = runEnv(t, map[string]string{}, "schema", "rigging", "create", "--format", "json")
	res := r.envelope(t)["result"].(map[string]any)
	if res["billing"] != "may-charge" || !strings.Contains(res["hint"].(string), "remesh create") {
		t.Errorf("schema billing %v, hint %v", res["billing"], res["hint"])
	}
	for _, f := range res["flags"].([]any) {
		f := f.(map[string]any)
		if want := map[string]any{"--model-url": "model"}[f["name"].(string)]; f["media"] != want {
			t.Errorf("%s media = %v, want %v", f["name"], f["media"], want)
		}
	}
}

// In ndjson, the last line of tasks stream -o carries what was saved.
func TestTasksStreamSavesTheFiles(t *testing.T) {
	h := newFileHost(t)
	done := h.task("SUCCEEDED", "image-to-3d", modelOutput)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi/v2/tasks/"+fileTaskID+"/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event:message\ndata:"+h.task("IN_PROGRESS", "image-to-3d", "null")+"\n\n")
			io.WriteString(w, "event:message\ndata:"+done+"\n\n")
		}
	})
	dir := outDir(t)
	r := runEnv(t, a.env(t), "tasks", "stream", fileTaskID, "-o", dir, "--format", "ndjson")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	got := lines(t, r.stdout)
	last := got[len(got)-1]
	if len(got) != 3 || last["event"] != "outcome" || field(last, "result.downloads.state") != "completed" {
		t.Fatalf("lines = %v", got)
	}
	if names := savedNames(t, last); !slices.Equal(names, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("saved %q", names)
	}
}

// The recovery command keeps the credential flag and a directory whose
// name looks like a file, and runs as printed.
func TestRecoveryKeepsTheCredentialAndTheDirectory(t *testing.T) {
	h := newFileHost(t)
	h.fail("/f/preview.png", http.StatusServiceUnavailable)
	task := h.task("SUCCEEDED", "image-to-3d", modelOutput)
	a := taskAPI(t, &task)
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	keyFile := filepath.Join(t.TempDir(), "Client\u2019s keys", "meshy.env")
	os.MkdirAll(filepath.Dir(keyFile), 0o755)
	os.WriteFile(keyFile, []byte("MESHY_API_KEY=msy_test_key\n"), 0o600)
	dir := filepath.Join(t.TempDir(), "job.v1") + "/"

	r := runEnv(t, env, "tasks", "get", fileTaskID, "-o", dir, "--api-key-file", keyFile, "--format", "json")
	if r.code != 7 {
		t.Fatalf("exit %d, want 7\n%s", r.code, r.stdout)
	}
	command := field(r.envelope(t), "error.recovery.command").(string)
	words := splitCommand(t, command)
	if !slices.Contains(words, "--api-key-file") || !strings.HasSuffix(words[slices.Index(words, "-o")+1], "job.v1/") {
		t.Fatalf("recovery command %q", command)
	}
	h.fail("/f/preview.png", 0)
	r = runEnv(t, env, append(words[1:], "--format", "json")...)
	if r.code != 0 || field(r.envelope(t), "result.downloads.state") != "completed" {
		t.Fatalf("%s: exit %d\n%s", command, r.code, r.stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "model.glb")); err != nil {
		t.Errorf("job.v1/ was not used as a directory: %v", err)
	}
}

func TestDownloadListChecksTheStatus(t *testing.T) {
	h := newFileHost(t)
	var task string
	a := taskAPI(t, &task)
	for status, code := range map[string]int{"IN_PROGRESS": 8, "FAILED": 1, "CANCELED": 1, "SUCCEEDED": 0} {
		task = h.task(status, "image-to-3d", modelOutput)
		if r := runEnv(t, a.env(t), "download", fileTaskID, "--list", "--format", "json"); r.code != code {
			t.Errorf("--list of a %s task: exit %d, want %d", status, r.code, code)
		}
	}
}

// A check's verdict has no files: -o with a file path saves its sidecar,
// and the paid task is not reported as a failure.
func TestCreateWaitSavesAVerdict(t *testing.T) {
	done := `{"id":"` + fileTaskID + `","type":"rig-check","status":"SUCCEEDED","progress":100,"output":{"riggable":true,"animatable":true,"animation_type":"biped","reasons":[]}}`
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/rigging/check":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, strings.Replace(done, `"SUCCEEDED"`, `"PENDING"`, 1))
		case r.Method == http.MethodGet:
			io.WriteString(w, done)
		}
	})
	dir := outDir(t)
	r := runEnv(t, a.env(t), "rigging", "check", "create", "--input-task-id", "t0", "--wait", "-o", filepath.Join(dir, "check.json"), "--format", "json")
	env := r.envelope(t)
	if r.code != 0 || field(env, "result.downloads.state") != "completed" {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	b, err := os.ReadFile(filepath.Join(dir, "check_meta.json"))
	if err != nil || !strings.Contains(string(b), `"riggable": true`) {
		t.Errorf("sidecar: %v\n%s", err, b)
	}
}

// A replay of a recorded --operation-id with -o sends no second create and
// saves the files again where the first run saved them.
func TestCreateReplaySavesAgain(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "rig", `{"rigged_character_glb_url":"https://f.test/f/rigged.glb"}`)
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, strings.Replace(task, `"SUCCEEDED"`, `"PENDING"`, 1))
		case r.Method == http.MethodGet:
			io.WriteString(w, task)
		}
	})
	env := a.env(t)
	dir := outDir(t)
	args := []string{"rigging", "create", "--model-url", "https://h.test/m.glb", "--operation-id", "rig-1", "--wait", "-o", dir, "--format", "json"}
	for run := 1; run <= 2; run++ {
		r := runEnv(t, env, args...)
		if r.code != 0 || field(r.envelope(t), "result.downloads.state") != "completed" || field(r.envelope(t), "result.task_id") != fileTaskID {
			t.Fatalf("run %d: exit %d\n%s", run, r.code, r.stdout)
		}
	}
	posts := 0
	for _, req := range a.requests() {
		if strings.HasPrefix(req, "POST ") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("%d creates sent, want 1", posts)
	}
}

// --asset names one file: a file path in another format is refused before
// anything is fetched.
func TestDownloadAssetToAPathOfAnotherFormat(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "rig", `{"rigged_character_glb_url":"https://f.test/f/rigged.glb","rigged_character_fbx_url":"https://f.test/f/rigged.fbx"}`)
	a := taskAPI(t, &task)
	r := runEnv(t, a.env(t), "download", fileTaskID, "--asset", "rigged_character_fbx_url", "-o", filepath.Join(outDir(t), "hero.glb"), "--format", "json")
	if r.code != 2 || len(h.auth) != 0 {
		t.Errorf("exit %d after %d file requests, want 2 after none\n%s", r.code, len(h.auth), r.stdout)
	}
}

// A wait that ends before the task does gives a command that waits and
// then saves the files, as the -o run would have.
func TestWaitTimeoutResumesTheSave(t *testing.T) {
	h := newFileHost(t)
	task := h.task("IN_PROGRESS", "image-to-3d", "null")
	a := taskAPI(t, &task)
	env := a.env(t)
	dir := outDir(t)
	r := runEnv(t, env, "tasks", "wait", fileTaskID, "--timeout", "0", "-o", dir, "--format", "json")
	if r.code != 8 {
		t.Fatalf("exit %d, want 8\n%s", r.code, r.stdout)
	}
	command := field(r.envelope(t), "error.recovery.command").(string)
	if next := field(r.envelope(t), "result.next.wait"); next != command {
		t.Errorf("next.wait %v, recovery %q", next, command)
	}
	words := splitCommand(t, command)
	if !slices.Contains(words, "-o") {
		t.Fatalf("recovery command %q does not save", command)
	}
	task = h.task("SUCCEEDED", "image-to-3d", modelOutput)
	r = runEnv(t, env, append(words[1:], "--format", "json")...)
	if got := savedNames(t, r.envelope(t)); r.code != 0 || !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Fatalf("%s: exit %d, saved %q", command, r.code, got)
	}
}

// The output check runs for every new submission, whatever the journal held
// for the id before, and a refused one sends nothing and leaves the id free.
func TestCreatePreflightFollowsTheSubmission(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"type":"invalid_request","code":"parameter_invalid_value","message":"no","doc_url":null}`)
	})
	env := a.env(t)
	taken := filepath.Join(t.TempDir(), "taken.glb")
	os.WriteFile(taken, nil, 0o644)
	create := func(out string) run {
		return runEnv(t, env, "rigging", "create", "--model-url", "https://h.test/m.glb", "--operation-id", "op-1", "--wait", "-o", out, "--format", "json")
	}
	posts := func() int {
		n := 0
		for _, r := range a.requests() {
			if strings.HasPrefix(r, "POST ") {
				n++
			}
		}
		return n
	}
	if r := create(taken); r.code != 11 || posts() != 0 {
		t.Fatalf("a taken path: exit %d after %d creates\n%s", r.code, posts(), r.stdout)
	}
	if r := runEnv(t, env, "operations", "show", "op-1", "--format", "json"); r.code != 5 {
		t.Fatalf("the refused create left a journal record: exit %d\n%s", r.code, r.stdout)
	}
	if r := create(filepath.Join(t.TempDir(), "free.glb")); r.code != 4 || posts() != 1 {
		t.Fatalf("the id is free again: exit %d after %d creates\n%s", r.code, posts(), r.stdout)
	}
	if r := runEnv(t, env, "operations", "resolve", "op-1", "--not-created", "--format", "json"); r.code != 0 {
		t.Fatalf("resolve: exit %d\n%s", r.code, r.stdout)
	}
	if r := create(taken); r.code != 11 || posts() != 1 {
		t.Errorf("after the record was released: exit %d after %d creates", r.code, posts())
	}
}

// An -o file name that is only an extension (out/.glb) is refused before
// any request: before a create is sent, and before a task is read or
// waited for, whatever state it is in.
func TestOutputThatIsOnlyAnExtensionSendsNothing(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	env := a.env(t)
	out := filepath.Join(t.TempDir(), ".glb")
	for _, args := range [][]string{
		{"rigging", "create", "--model-url", "https://h.test/m.glb", "--wait", "-o", out},
		{"tasks", "get", fileTaskID, "-o", out},
		{"tasks", "wait", fileTaskID, "--timeout", "0", "-o", out},
		{"download", fileTaskID, "-o", out},
	} {
		r := runEnv(t, env, append(args, "--format", "json")...)
		if r.code != 2 || field(r.envelope(t), "error.code") != "usage" || len(a.requests()) != 0 {
			t.Errorf("%v: exit %d after %v\n%s", args, r.code, a.requests(), r.stdout)
		}
	}
}

// A login due for a refresh is not refreshed for a create whose output path
// is refused: the refusal comes first and sends nothing at all.
func TestCreateRefusedBeforeARefresh(t *testing.T) {
	e, srv := oauthEnv(t)
	dueLogin(t, e, srv)
	taken := filepath.Join(t.TempDir(), "taken.glb")
	os.WriteFile(taken, nil, 0o644)
	r, _ := e.run(t, "rigging", "create", "--model-url", "https://h.test/m.glb", "--wait", "-o", taken)
	refreshes, _, _, _, calls := srv.Counts()
	if r.code != 11 || refreshes != 0 || calls != 0 {
		t.Errorf("exit %d after %d refreshes and %d API calls; want 11 after none\n%s", r.code, refreshes, calls, r.stdout)
	}
}
