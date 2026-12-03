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
)

const (
	previewTaskID = "0193d3c0-0000-7000-8000-0000000000a1"
	refineTaskID  = "0193d3c0-0000-7000-8000-0000000000a2"
	imageTaskID   = "0193d3c0-0000-7000-8000-0000000000a3"
)

// makeServer is the API make talks to: the creates it sends, by step, and
// the tasks they made. A step with no create reply is accepted and its
// task PENDING; a task with no entry is answered 404.
type makeServer struct {
	*api
	files   *fileHost
	mu      sync.Mutex
	creates map[string]reply  // preview, refine, image → the create's reply
	tasks   map[string]string // task id → the task GET returns
	// goneAfter is a task id: once a GET of it is answered, the server
	// takes no new connection, so the next create is never sent.
	goneAfter string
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
		step, id := "", ""
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/text-to-3d":
			step, id = "preview", previewTaskID
			if strings.Contains(s.lastBody(), `"mode":"refine"`) {
				step, id = "refine", refineTaskID
			}
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/image-to-3d":
			step, id = "image", imageTaskID
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/openapi/v2/tasks/"):
			id := strings.TrimPrefix(r.URL.Path, "/openapi/v2/tasks/")
			task, ok := s.tasks[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"type":"not_found","code":"task_not_found","message":"no such task","doc_url":null}`)
				return
			}
			if id == s.goneAfter {
				w.Header().Set("Connection", "close")
				s.api.srv.Listener.Close()
			}
			io.WriteString(w, task)
			return
		default:
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if rep, ok := s.creates[step]; ok {
			w.WriteHeader(rep.status)
			io.WriteString(w, rep.body)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"`+id+`","status":"PENDING"}`)
	})
	return s
}

// lastBody is the body of the request being served.
func (s *makeServer) lastBody() string {
	got := s.api.requests()
	if parts := strings.SplitN(got[len(got)-1], " ", 3); len(parts) == 3 {
		return parts[2]
	}
	return ""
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

const (
	previewBody = `{"mode":"preview","prompt":"a low-poly fox","target_formats":["glb"]}`
	refineBody  = `{"mode":"refine","preview_task_id":"` + previewTaskID + `","enable_pbr":true,"texture_resolution":"4k","target_formats":["glb"]}`
)

// A prompt runs the preview, waits for it, refines it, waits, and saves the
// refine's files.
func TestMakeTextRunsPreviewThenRefineAndSaves(t *testing.T) {
	s := newMakeServer(t)
	s.set(previewTaskID, "text-to-3d-preview", "SUCCEEDED")
	s.set(refineTaskID, "text-to-3d-refine", "SUCCEEDED")
	dir := outDir(t)
	r := runEnv(t, s.env(t), "make", "a low-poly fox", "-o", dir, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	lines, bodies := s.sent(t)
	want := []string{
		"POST /openapi/v2/text-to-3d", "GET /openapi/v2/tasks/" + previewTaskID,
		"POST /openapi/v2/text-to-3d", "GET /openapi/v2/tasks/" + refineTaskID,
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("requests %q, want %q", lines, want)
	}
	if !reflect.DeepEqual(bodies[0], decode(t, previewBody)) || !reflect.DeepEqual(bodies[1], decode(t, refineBody)) {
		t.Errorf("bodies %v", bodies)
	}
	env := r.envelope(t)
	if field(env, "command") != "make" || field(env, "result.route") != "text" || field(env, "result.estimated_credits") != 30.0 {
		t.Errorf("envelope %v", env)
	}
	executed, _ := field(env, "result.executed").([]any)
	if len(executed) != 2 || field(executed[0], "task_id") != previewTaskID || field(executed[0], "status") != "SUCCEEDED" ||
		field(executed[1], "task_id") != refineTaskID || field(executed[1], "action") != "refine" || field(executed[1], "state") != "accepted" {
		t.Errorf("executed %v", executed)
	}
	if p, _ := field(env, "result.pending_steps").([]any); len(p) != 0 || field(env, "result.resume") != nil {
		t.Errorf("pending_steps %v, resume %v; want none", p, field(env, "result.resume"))
	}
	if field(env, "result.task_id") != refineTaskID || field(env, "result.task.status") != "SUCCEEDED" {
		t.Errorf("task %v", field(env, "result.task"))
	}
	// Only the last step's files are saved.
	if got := savedNames(t, env); !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("saved %q", got)
	}
	// The preview's files are not fetched: two files, for the refine.
	s.files.mu.Lock()
	n := len(s.files.auth)
	s.files.mu.Unlock()
	if n != 2 {
		t.Errorf("%d file requests, want 2", n)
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

// --dry-run prints each step's request and the estimate, and sends nothing.
func TestMakeDryRun(t *testing.T) {
	s := newMakeServer(t)
	r := runEnv(t, s.env(t), "make", "a low-poly fox", "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got := s.api.requests(); len(got) != 0 {
		t.Fatalf("sent %q", got)
	}
	env := r.envelope(t)
	steps, _ := field(env, "result.steps").([]any)
	if field(env, "result.dry_run") != true || field(env, "result.estimated_credits") != 30.0 || len(steps) != 2 {
		t.Fatalf("result %v", field(env, "result"))
	}
	if field(steps[0], "request.method") != "POST" || !strings.HasSuffix(field(steps[0], "request.url").(string), "/openapi/v2/text-to-3d") ||
		!reflect.DeepEqual(field(steps[0], "request.body"), decode(t, previewBody)) || field(steps[0], "estimated_credits") != 20.0 {
		t.Errorf("step 1 %v", steps[0])
	}
	if field(steps[1], "request.body.preview_task_id") != "<step 1 task id>" || field(steps[1], "action") != "refine" || field(steps[1], "estimated_credits") != 10.0 {
		t.Errorf("step 2 %v", steps[1])
	}
	if !strings.Contains(field(env, "result.note").(string), pricingDocs) {
		t.Errorf("note %v", field(env, "result.note"))
	}

	// A local image is named, not read into the plan.
	photo := filepath.Join(t.TempDir(), "cat.png")
	os.WriteFile(photo, pngFile, 0o644)
	r = runEnv(t, s.env(t), "make", photo, "--dry-run", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	url, _ := field(r.envelope(t), "result.steps").([]any)
	if got, _ := field(url[0], "request.body.image_url").(string); !strings.Contains(got, "cat.png") || strings.HasPrefix(got, "data:image/png;base64,iVBOR") {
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
		"-o naming another model format":     {[]string{"a fox", "-o", filepath.Join(t.TempDir(), "fox.fbx")}, 2, "names none of the files the task will bring (model.glb, thumbnail.png)"},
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

// When the chain breaks, the result keeps every task make created, the
// steps that have none, and resume only when continuing cannot pay twice.
func TestMakeStopsWhereTheChainBreaks(t *testing.T) {
	refineCommand := "meshy text-to-3d create --mode refine --preview-task-id " + previewTaskID +
		" --enable-pbr=true --texture-resolution 4k --target-formats glb --wait"
	cases := map[string]struct {
		preview, refine string // task statuses; "" for no task
		refineCreate    *reply
		args            []string
		code            int
		errCode         string
		creates         int
		executed        []string // action:state:status
		pending         []string
		taskID, status  any // the task reported at the top
		resume          any
		gone            bool // the server goes away once the preview SUCCEEDED
	}{
		"the preview FAILED": {
			preview: "FAILED", code: 1, errCode: "task_failed", creates: 1,
			executed: []string{"preview:accepted:FAILED"}, pending: []string{"refine"}, taskID: previewTaskID, status: "FAILED", resume: nil,
		},
		"the preview was CANCELED": {
			preview: "CANCELED", code: 1, errCode: "task_failed", creates: 1,
			executed: []string{"preview:accepted:CANCELED"}, pending: []string{"refine"}, taskID: previewTaskID, status: "CANCELED", resume: nil,
		},
		"the preview is still running at --timeout": {
			preview: "IN_PROGRESS", args: []string{"--timeout", "0"}, code: 8, errCode: "timed_out", creates: 1,
			executed: []string{"preview:accepted:IN_PROGRESS"}, pending: []string{"refine"}, taskID: previewTaskID, status: "IN_PROGRESS", resume: refineCommand,
		},
		"the refine is refused": {
			preview: "SUCCEEDED", code: 9, errCode: "credit", creates: 2,
			refineCreate: &reply{status: 402, body: `{"type":"insufficient_credits","code":"insufficient_credits","message":"no credits","doc_url":null}`},
			executed:     []string{"preview:accepted:SUCCEEDED", "refine:rejected:"}, pending: []string{"refine"}, taskID: previewTaskID, status: "SUCCEEDED", resume: refineCommand,
		},
		"the refine was never sent": {
			preview: "SUCCEEDED", gone: true, code: 7, errCode: "network", creates: 1,
			executed: []string{"preview:accepted:SUCCEEDED"}, pending: []string{"refine"}, taskID: previewTaskID, status: "SUCCEEDED", resume: refineCommand,
		},
		"the refine's outcome is unknown": {
			preview: "SUCCEEDED", code: 10, errCode: "submission_unknown", creates: 2,
			refineCreate: &reply{status: 502, body: `bad gateway`},
			executed:     []string{"preview:accepted:SUCCEEDED", "refine:unknown:"}, pending: nil, taskID: previewTaskID, status: "SUCCEEDED", resume: nil,
		},
		"the refine FAILED": {
			preview: "SUCCEEDED", refine: "FAILED", code: 1, errCode: "task_failed", creates: 2,
			executed: []string{"preview:accepted:SUCCEEDED", "refine:accepted:FAILED"}, pending: nil, taskID: refineTaskID, status: "FAILED", resume: nil,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newMakeServer(t)
			s.set(previewTaskID, "text-to-3d-preview", c.preview)
			if c.refine != "" {
				s.set(refineTaskID, "text-to-3d-refine", c.refine)
			}
			if c.refineCreate != nil {
				s.creates["refine"] = *c.refineCreate
			}
			if c.gone {
				s.goneAfter = previewTaskID
			}
			r := runEnv(t, s.env(t), append([]string{"make", "a low-poly fox", "--format", "json"}, c.args...)...)
			env := r.envelope(t)
			if r.code != c.code || field(env, "error.code") != c.errCode {
				t.Fatalf("exit %d, error %v; want %d %s", r.code, field(env, "error"), c.code, c.errCode)
			}
			lines, _ := s.sent(t)
			if n := len(slices.DeleteFunc(lines, func(l string) bool { return !strings.HasPrefix(l, "POST") })); n != c.creates {
				t.Errorf("%d creates, want %d", n, c.creates)
			}
			var executed []string
			for _, e := range field(env, "result.executed").([]any) {
				status, _ := field(e, "status").(string)
				executed = append(executed, field(e, "action").(string)+":"+field(e, "state").(string)+":"+status)
			}
			if !slices.Equal(executed, c.executed) {
				t.Errorf("executed %q, want %q", executed, c.executed)
			}
			var pending []string
			for _, p := range field(env, "result.pending_steps").([]any) {
				pending = append(pending, field(p, "action").(string))
			}
			if !slices.Equal(pending, c.pending) {
				t.Errorf("pending_steps %q, want %q", pending, c.pending)
			}
			if field(env, "result.task_id") != c.taskID || field(env, "result.task.status") != c.status || field(env, "result.resume") != c.resume {
				t.Errorf("task_id %v, task.status %v, resume %v; want %v, %v, %v",
					field(env, "result.task_id"), field(env, "result.task.status"), field(env, "result.resume"), c.taskID, c.status, c.resume)
			}
			// The task reported is the one the submission made.
			if c.taskID != nil && field(env, "result.submission.task_id") != c.taskID {
				t.Errorf("submission %v", field(env, "result.submission"))
			}
		})
	}
}

// resume runs as printed: once the preview SUCCEEDED, it refines it and,
// when the run saved files, saves the refine's where the run would have.
func TestMakeResumeRunsAsPrinted(t *testing.T) {
	s := newMakeServer(t)
	s.set(previewTaskID, "text-to-3d-preview", "IN_PROGRESS")
	env := s.env(t)
	dir := outDir(t)
	r := runEnv(t, env, "make", "a low-poly fox", "--timeout", "0", "-o", dir, "--format", "json")
	if r.code != 8 {
		t.Fatalf("exit %d, want 8\n%s", r.code, r.stdout)
	}
	e := r.envelope(t)
	// The error's own recovery waits for the preview; resume continues.
	if field(e, "error.recovery.command") != "meshy tasks wait "+previewTaskID {
		t.Errorf("recovery %v", field(e, "error.recovery"))
	}
	resume, _ := field(e, "result.resume").(string)
	words := splitCommand(t, resume)
	if !slices.Contains(words, "-o") {
		t.Fatalf("resume %q does not save", resume)
	}
	s.set(previewTaskID, "text-to-3d-preview", "SUCCEEDED")
	s.set(refineTaskID, "text-to-3d-refine", "SUCCEEDED")
	r = runEnv(t, env, append(words[1:], "--format", "json")...)
	if r.code != 0 {
		t.Fatalf("%s: exit %d\n%s", resume, r.code, r.stdout)
	}
	_, bodies := s.sent(t)
	if got := bodies[len(bodies)-1]; !reflect.DeepEqual(got, decode(t, refineBody)) {
		t.Errorf("refine body %v", got)
	}
	if got := savedNames(t, r.envelope(t)); !slices.Equal(got, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("saved %q", got)
	}
}

// Step progress goes to stderr in pretty, and stdout stays the result.
func TestMakePrettyShowsTheSteps(t *testing.T) {
	s := newMakeServer(t)
	s.set(previewTaskID, "text-to-3d-preview", "SUCCEEDED")
	s.set(refineTaskID, "text-to-3d-refine", "SUCCEEDED")
	r := runEnv(t, s.env(t), "make", "a low-poly fox", "--format", "pretty")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	for _, want := range []string{"make: step 1/2, text-to-3d preview", "make: step 2/2, text-to-3d refine"} {
		if !strings.Contains(r.stderr, want) || strings.Contains(r.stdout, want) {
			t.Errorf("stderr %q, stdout %q; want %q on stderr only", r.stderr, r.stdout, want)
		}
	}
}

// Pretty prints no result, so a run that stops where it can continue says
// how in a hint line of its own, after the error's own hint.
func TestMakePrettyShowsResume(t *testing.T) {
	const creditHintStart = "Out of credits, or this request needs a paid plan"
	resume := "once task " + previewTaskID + " SUCCEEDED, continue with: meshy text-to-3d create --mode refine --preview-task-id " + previewTaskID
	for name, c := range map[string]struct {
		preview string
		refine  *reply
		code    int
		want    []string
	}{
		"the preview is still running": {"IN_PROGRESS", nil, 8, []string{
			"error: task " + previewTaskID + " did not reach a final status", "\nhint: " + resume}},
		"the refine is refused": {"SUCCEEDED", &reply{status: 402, body: `{"type":"insufficient_credits","code":"insufficient_credits","message":"no credits","doc_url":null}`}, 9, []string{
			"\nhint: " + creditHintStart, "insufficient_credits\nhint: " + resume}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newMakeServer(t)
			s.set(previewTaskID, "text-to-3d-preview", c.preview)
			if c.refine != nil {
				s.creates["refine"] = *c.refine
			}
			r := runEnv(t, s.env(t), "make", "a low-poly fox", "--timeout", "0", "--format", "pretty")
			if r.code != c.code {
				t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
			}
			for _, w := range c.want {
				if !strings.Contains(r.stderr, w) {
					t.Errorf("stderr %q; want %q", r.stderr, w)
				}
			}
		})
	}
}
