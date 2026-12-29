package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/exec"
)

const (
	textTaskID  = "0193d3c0-0000-7000-8000-0000000000a1"
	imageTaskID = "0193d3c0-0000-7000-8000-0000000000a3"
)

// makeServer is the API make talks to: the create it sends, by route, and
// the task it made. A route with no create reply is accepted and its task
// PENDING; a task with no entry is answered 404.
type makeServer struct {
	*api
	files   *fileHost
	mu      sync.Mutex
	creates map[string]reply  // text, image → the create's reply
	tasks   map[string]string // task id → the task GET returns
}

func newMakeServer(t *testing.T) *makeServer {
	s := &makeServer{files: newFileHost(t), creates: map[string]reply{}, tasks: map[string]string{}}
	s.api = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer msy_test_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		route, id := "", ""
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/text-to-3d":
			route, id = "text", textTaskID
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/image-to-3d":
			route, id = "image", imageTaskID
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/openapi/v2/tasks/"):
			task, ok := s.tasks[strings.TrimPrefix(r.URL.Path, "/openapi/v2/tasks/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"type":"not_found","code":"task_not_found","message":"no such task","doc_url":null}`)
				return
			}
			io.WriteString(w, task)
			return
		default:
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if rep, ok := s.creates[route]; ok {
			w.WriteHeader(rep.status)
			io.WriteString(w, rep.body)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"`+id+`","status":"PENDING"}`)
	})
	return s
}

// task is a task GET answers with, its file URLs on the file host.
func (s *makeServer) task(id, typ, status string) string {
	out := "null"
	if status == "SUCCEEDED" {
		out = strings.ReplaceAll(modelOutput, "https://f.test", s.files.srv.URL)
	}
	return `{"id":"` + id + `","type":"` + typ + `","status":"` + status + `","progress":100,"output":` + out + `}`
}

func (s *makeServer) set(id, typ, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[id] = s.task(id, typ, status)
}

// sent is each request as "METHOD /path", with the body of a POST decoded.
func (s *makeServer) sent(t *testing.T) ([]string, []map[string]any) {
	t.Helper()
	var lines []string
	var bodies []map[string]any
	for _, l := range s.api.requests() {
		parts := strings.SplitN(l, " ", 3)
		lines = append(lines, parts[0]+" "+parts[1])
		if parts[0] == http.MethodPost {
			var b map[string]any
			if err := json.Unmarshal([]byte(parts[2]), &b); err != nil {
				t.Fatalf("POST body %q: %v", parts[2], err)
			}
			bodies = append(bodies, b)
		}
	}
	return lines, bodies
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// textBody is the one-call textured create a prompt sends, the image
// route's request with a prompt in place of the image.
const textBody = `{"prompt":"a lovely baby husky","should_texture":true,"texture_model":"meshy-7","enable_pbr":true,"texture_resolution":"4k","target_formats":["glb"]}`

// A prompt runs one textured text-to-3d task, waits for it, and saves its
// files.
func TestMakeTextRunsOneTaskAndSaves(t *testing.T) {
	s := newMakeServer(t)
	s.set(textTaskID, "text-to-3d", "SUCCEEDED")
	dir := outDir(t)
	r := runEnv(t, s.env(t), "make", "a lovely baby husky", "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	lines, bodies := s.sent(t)
	if want := []string{"POST /openapi/v2/text-to-3d", "GET /openapi/v2/tasks/" + textTaskID}; !slices.Equal(lines, want) {
		t.Fatalf("requests %q, want %q", lines, want)
	}
	if !reflect.DeepEqual(bodies[0], decode(t, textBody)) {
		t.Errorf("body %v", bodies[0])
	}
	env := r.envelope(t)
	if field(env, "command") != "make" || field(env, "result.route") != "text" || field(env, "result.estimated_credits") != 30.0 {
		t.Errorf("envelope %v", env)
	}
	if field(env, "result.task_id") != textTaskID || field(env, "result.task.status") != "SUCCEEDED" || field(env, "result.submission.task_id") != textTaskID {
		t.Errorf("result %v", field(env, "result"))
	}
	if got := savedNames(t, env); !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("saved %q", got)
	}
	if want := acceptedLine(textTaskID) + statusLine(textTaskID, "SUCCEEDED"); r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

// An image, a local file or a URL, runs one textured image-to-3d task.
func TestMakeImage(t *testing.T) {
	photo := filepath.Join(t.TempDir(), "my photos", "猫.png")
	os.MkdirAll(filepath.Dir(photo), 0o755)
	os.WriteFile(photo, pngFile, 0o644)
	cases := map[string]struct{ input, imageURL string }{
		"a local file": {photo, "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngFile)},
		"a URL":        {"https://h.test/cat.png", "https://h.test/cat.png"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newMakeServer(t)
			s.set(imageTaskID, "image-to-3d", "SUCCEEDED")
			r := runEnv(t, s.env(t), "make", c.input, "--format", "json")
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stdout)
			}
			lines, bodies := s.sent(t)
			if !slices.Equal(lines, []string{"POST /openapi/v2/image-to-3d", "GET /openapi/v2/tasks/" + imageTaskID}) {
				t.Fatalf("requests %q", lines)
			}
			want := map[string]any{
				"image_url": c.imageURL, "should_texture": true, "texture_model": "meshy-7",
				"enable_pbr": true, "texture_resolution": "4k", "target_formats": []any{"glb"},
			}
			if !reflect.DeepEqual(bodies[0], want) {
				t.Errorf("body %.200v, want %.200v", bodies[0], want)
			}
			env := r.envelope(t)
			if field(env, "result.route") != "image" || field(env, "result.task_id") != imageTaskID || field(env, "result.estimated_credits") != 30.0 {
				t.Errorf("result %v", field(env, "result"))
			}
		})
	}
}

// A file that exists is the image, even with no extension and no path
// shape; one that is not an image is refused before the create.
func TestMakeTakesAnExistingFileAsTheImage(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile(filepath.Join(dir, "reference"), pngFile, 0o644)
	os.WriteFile(filepath.Join(dir, "notes"), []byte("a lovely baby husky, please"), 0o644)
	s := newMakeServer(t)
	s.set(imageTaskID, "image-to-3d", "SUCCEEDED")
	r := runEnv(t, s.env(t), "make", "reference", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	lines, bodies := s.sent(t)
	if !slices.Equal(lines, []string{"POST /openapi/v2/image-to-3d", "GET /openapi/v2/tasks/" + imageTaskID}) {
		t.Fatalf("requests %q", lines)
	}
	if got, _ := bodies[0]["image_url"].(string); got != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(pngFile) {
		t.Errorf("image_url %.80q", got)
	}
	r = runEnv(t, s.env(t), "make", "notes", "--format", "json")
	if lines, _ := s.sent(t); r.code != 2 || len(lines) != 2 {
		t.Errorf("a file that is not an image: exit %d, requests %q\n%s", r.code, lines, r.stdout)
	}
	// An argument with spaces around it or a dot at its end that names a
	// file, as given or trimmed (Windows drops a path's trailing spaces
	// and dots), is refused rather than guessed: nothing is sent.
	for _, arg := range []string{"reference ", " reference", "reference."} {
		r = runEnv(t, s.env(t), "make", arg, "--format", "json")
		if lines, _ := s.sent(t); r.code != 2 || len(lines) != 2 {
			t.Errorf("%q: exit %d, requests %q\n%s", arg, r.code, lines, r.stdout)
		}
	}
	// With no file to match, it is a prompt, with its spaces trimmed.
	s.set(textTaskID, "text-to-3d", "SUCCEEDED")
	r = runEnv(t, s.env(t), "make", " a lovely baby husky. ", "--format", "json")
	lines, bodies = s.sent(t)
	if r.code != 0 || len(lines) != 4 || lines[2] != "POST /openapi/v2/text-to-3d" || bodies[1]["prompt"] != "a lovely baby husky." {
		t.Errorf("a prompt with spaces and a dot: exit %d, requests %q\n%s", r.code, lines, r.stdout)
	}
	if runtime.GOOS == "windows" {
		return // Windows file names cannot end in a space or a dot.
	}
	// The same refusal where only the name as given ("spaced "), or with
	// its spaces trimmed ("actual.png."), is a file.
	os.WriteFile(filepath.Join(dir, "spaced "), pngFile, 0o644)
	os.WriteFile(filepath.Join(dir, "actual.png."), pngFile, 0o644)
	for _, arg := range []string{"spaced ", " actual.png."} {
		r = runEnv(t, s.env(t), "make", arg, "--format", "json")
		if lines, _ := s.sent(t); r.code != 2 || len(lines) != 4 {
			t.Errorf("%q: exit %d, requests %q\n%s", arg, r.code, lines, r.stdout)
		}
	}
}

// make always sends the default model, so its help sends work that needs
// another one to the create commands and the model guide.
func TestMakeHelpNamesTheModelGuide(t *testing.T) {
	r := runEnv(t, map[string]string{}, "make", "--help")
	if r.code != 0 || !strings.Contains(r.stdout, "make has no option for the model") || !strings.Contains(r.stdout, modelsDocs) {
		t.Errorf("exit %d\n%s", r.code, r.stdout)
	}
	if strings.Contains(r.stdout, "--ai-model") {
		t.Error("make --help lists --ai-model, but says make has no option for the model")
	}
}

// --dry-run prints the request and the estimate, and sends nothing.
func TestMakeDryRun(t *testing.T) {
	s := newMakeServer(t)
	r := runEnv(t, s.env(t), "make", "a lovely baby husky", "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got := s.api.requests(); len(got) != 0 {
		t.Fatalf("sent %q", got)
	}
	env := r.envelope(t)
	if field(env, "result.dry_run") != true || field(env, "result.route") != "text" || field(env, "result.command") != "text-to-3d create" ||
		field(env, "result.estimated_credits") != 30.0 {
		t.Fatalf("result %v", field(env, "result"))
	}
	if field(env, "result.request.method") != "POST" || !strings.HasSuffix(field(env, "result.request.url").(string), "/openapi/v2/text-to-3d") ||
		!reflect.DeepEqual(field(env, "result.request.body"), decode(t, textBody)) {
		t.Errorf("request %v", field(env, "result.request"))
	}
	if note := field(env, "result.note").(string); !strings.Contains(note, pricingDocs) || !strings.HasSuffix(note, exec.PlanNote) {
		t.Errorf("note %v", field(env, "result.note"))
	}

	// A local image is not inlined: only enough of it is read to tell its
	// type, and the plan names it.
	photo := filepath.Join(t.TempDir(), "cat.png")
	os.WriteFile(photo, pngFile, 0o644)
	r = runEnv(t, s.env(t), "make", photo, "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got, _ := field(r.envelope(t), "result.request.body.image_url").(string); !strings.Contains(got, "cat.png") || strings.HasPrefix(got, "data:image/png;base64,iVBOR") {
		t.Errorf("image_url %q, want the file named", got)
	}
}

// A run that would be refused is refused before anything is sent.
func TestMakeRefusesBeforeSending(t *testing.T) {
	s := newMakeServer(t)
	env := s.env(t)
	taken := filepath.Join(t.TempDir(), "taken.glb")
	os.WriteFile(taken, nil, 0o644)
	holdsModel := t.TempDir()
	os.WriteFile(filepath.Join(holdsModel, "model.glb"), nil, 0o644)
	holdsPreview := t.TempDir()
	os.WriteFile(filepath.Join(holdsPreview, "thumbnail.png"), nil, 0o644)
	cases := map[string]struct {
		args []string
		code int
		want string
	}{
		"an estimate above --max-credits":    {[]string{"a fox", "--max-credits", "29"}, 2, "the estimate is 30 credits"},
		"a missing file shaped like a path":  {[]string{"./nope/cat.png"}, 2, "no such image"},
		"a missing file named like an image": {[]string{"cat.jpg"}, 2, "no such image"},
		"a directory":                        {[]string{t.TempDir() + string(filepath.Separator)}, 2, "no such image"},
		"a data URI":                         {[]string{"data:image/png;base64,iVBOR"}, 2, "data: URI"},
		"an empty prompt":                    {[]string{"  "}, 2, "needs a prompt"},
		"a negative --timeout":               {[]string{"a fox", "--timeout", "-1"}, 2, "--timeout"},
		"-o naming a file that exists":       {[]string{"a fox", "-o", taken}, 11, "nothing was submitted"},
		"-o naming another model format":     {[]string{"a fox", "-o", filepath.Join(t.TempDir(), "fox.fbx")}, 2, "names none of the files the task can bring (model.glb, thumbnail.png)"},
		"-o a directory holding model.glb":   {[]string{"a fox", "-o", holdsModel + string(filepath.Separator)}, 11, "model.glb already exists"},
		"-o a directory holding the preview": {[]string{"a fox", "-o", holdsPreview + string(filepath.Separator)}, 11, "thumbnail.png already exists"},
		"no argument":                        {nil, 2, "accepts 1 arg"},
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		// Permission bits stop neither Windows nor root.
		readOnly := t.TempDir()
		os.Chmod(readOnly, 0o555)
		t.Cleanup(func() { os.Chmod(readOnly, 0o755) })
		cases["-o a directory that takes no file"] = struct {
			args []string
			code int
			want string
		}{[]string{"a fox", "-o", filepath.Join(readOnly, "out") + string(filepath.Separator)}, 11, "nothing was submitted"}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := runEnv(t, env, append(append([]string{"make"}, c.args...), "--format", "json")...)
			if r.code != c.code || !strings.Contains(r.stdout, c.want) {
				t.Errorf("exit %d, want %d with %q\n%s", r.code, c.code, c.want, r.stdout)
			}
		})
	}
	// A file already there is kept: the way on is another path.
	for _, dir := range []string{holdsModel, holdsPreview} {
		e := runEnv(t, env, "make", "a fox", "-o", dir+string(filepath.Separator), "--format", "json").envelope(t)
		if field(e, "error.recovery.action") != "choose_path" {
			t.Errorf("-o %s: recovery %v, want choose_path", dir, field(e, "error.recovery"))
		}
	}
	if got := s.api.requests(); len(got) != 0 {
		t.Errorf("sent %q", got)
	}
	// The estimate itself is within the limit.
	r := runEnv(t, env, "make", "a fox", "--max-credits", "30", "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Errorf("--max-credits 30: exit %d\n%s", r.code, r.stdout)
	}
}

// -o naming an image saves the preview, as 0.8 does: the download picks
// the file by the path's extension.
func TestMakeSavesThePreviewToAnImagePath(t *testing.T) {
	s := newMakeServer(t)
	s.set(imageTaskID, "image-to-3d", "SUCCEEDED")
	out := filepath.Join(outDir(t), "fox.png")
	r := runEnv(t, s.env(t), "make", "https://h.test/cat.png", "-o", out, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got := savedNames(t, r.envelope(t)); !slices.Equal(got, []string{"fox.png"}) {
		t.Errorf("saved %q", got)
	}
	if b, _ := os.ReadFile(out); !bytes.Equal(b, pngFile) {
		t.Errorf("fox.png holds %d bytes, not the preview", len(b))
	}
}

// Above a --workspace not created yet, the check that the output directory
// takes a file writes nothing: a read-only parent does not stop the run
// before it is sent, and nothing appears in it.
func TestMakeWritesNothingAboveANewWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits stop neither Windows nor root")
	}
	s := newMakeServer(t)
	s.set(imageTaskID, "image-to-3d", "SUCCEEDED")
	parent := t.TempDir()
	os.Chmod(parent, 0o555)
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	ws := filepath.Join(parent, "ws")
	runEnv(t, s.env(t), "make", "https://h.test/cat.png", "--workspace", ws, "-o", filepath.Join(ws, "out")+string(filepath.Separator), "--format", "json")
	if lines, _ := s.sent(t); len(lines) == 0 || lines[0] != "POST /openapi/v2/image-to-3d" {
		t.Errorf("requests %q, want the create sent", lines)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("%s holds %v", parent, entries)
	}
}

// When the task does not succeed, or the create fails, the result still
// names the route, the estimate and whatever task the create made, and the
// create is never sent again.
func TestMakeReportsTheTaskWhenItStops(t *testing.T) {
	const baseMark = "<base>" // MESHY_BASE_URL_V2, known once the server is up
	wait := "meshy tasks wait " + textTaskID + " --base-url-v2 " + baseMark
	cases := map[string]struct {
		status   string // the task's status; "" for no task
		create   *reply
		args     []string
		code     int
		errCode  string
		state    string // the submission's state
		taskID   any
		next     any // the next wait command; none once the task is final
		recovery any
		down     bool // the API takes no connection
	}{
		"the task FAILED":       {status: "FAILED", code: 1, errCode: "task_failed", state: "accepted", taskID: textTaskID, next: nil},
		"the task was CANCELED": {status: "CANCELED", code: 1, errCode: "task_failed", state: "accepted", taskID: textTaskID, next: nil},
		"the task is still running at --timeout": {
			status: "IN_PROGRESS", args: []string{"--timeout", "0"}, code: 8, errCode: "timed_out", state: "accepted", taskID: textTaskID, next: wait, recovery: wait,
		},
		"the create is refused": {
			create: &reply{status: 402, body: `{"type":"insufficient_credits","code":"insufficient_credits","message":"no credits","doc_url":null}`},
			code:   9, errCode: "credit", state: "rejected", taskID: nil, next: nil,
		},
		"the create's outcome is unknown": {
			create: &reply{status: 502, body: `bad gateway`},
			code:   10, errCode: "submission_unknown", state: "unknown", taskID: nil, next: nil,
		},
		"the create was never sent": {down: true, code: 7, errCode: "network", state: "not_submitted", taskID: nil, next: nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newMakeServer(t)
			if c.status != "" {
				s.set(textTaskID, "text-to-3d", c.status)
			}
			if c.create != nil {
				s.creates["text"] = *c.create
			}
			env := s.env(t)
			if c.down {
				s.api.srv.Close()
			}
			r := runEnv(t, env, append([]string{"make", "a lovely baby husky", "--format", "json"}, c.args...)...)
			out := r.envelope(t)
			if r.code != c.code || field(out, "error.code") != c.errCode {
				t.Fatalf("exit %d, error %v; want %d %s", r.code, field(out, "error"), c.code, c.errCode)
			}
			want := 1
			if c.down {
				want = 0
			}
			lines, _ := s.sent(t)
			if n := len(slices.DeleteFunc(lines, func(l string) bool { return !strings.HasPrefix(l, "POST") })); n != want {
				t.Errorf("%d creates, want %d", n, want)
			}
			// The operation is named, for operations resolve.
			if id, _ := field(out, "result.submission.operation_id").(string); id == "" {
				t.Errorf("submission %v names no operation", field(out, "result.submission"))
			}
			if field(out, "result.route") != "text" || field(out, "result.estimated_credits") != 30.0 {
				t.Errorf("result %v", field(out, "result"))
			}
			if c.next == wait {
				c.next = strings.ReplaceAll(wait, baseMark, env["MESHY_BASE_URL_V2"])
			}
			if c.recovery == wait {
				c.recovery = strings.ReplaceAll(wait, baseMark, env["MESHY_BASE_URL_V2"])
			}
			if field(out, "result.submission.state") != c.state || field(out, "result.task_id") != c.taskID || field(out, "result.next.wait") != c.next {
				t.Errorf("submission %v, task_id %v, next %v; want %s, %v, %v",
					field(out, "result.submission"), field(out, "result.task_id"), field(out, "result.next"), c.state, c.taskID, c.next)
			}
			if c.status != "" && field(out, "result.task.status") != c.status {
				t.Errorf("task %v, want %s", field(out, "result.task"), c.status)
			}
			// stderr names the task only once the API accepted it.
			progress := ""
			if c.taskID != nil {
				progress = acceptedLine(textTaskID) + statusLine(textTaskID, c.status)
			}
			if got := progressOf(r.stderr); got != progress {
				t.Errorf("progress on stderr %q, want %q", got, progress)
			}
			if c.recovery != nil && field(out, "error.recovery.command") != c.recovery {
				t.Errorf("recovery %v, want %v", field(out, "error.recovery"), c.recovery)
			}
		})
	}
}
