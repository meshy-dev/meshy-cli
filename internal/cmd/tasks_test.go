package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// These tests run the real command tree and executor against a mock API
// served in-process, inside a synctest bubble: time is fake, so a 10s
// Retry-After costs nothing and the times below are exact.

// handlerTransport serves each request with h in-process. The body streams
// as the handler writes it, and the request's context ending aborts a read,
// as on a real connection.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	w := &pipeResponse{header: http.Header{}, body: pw, ready: make(chan struct{})}
	context.AfterFunc(req.Context(), func() { pr.CloseWithError(req.Context().Err()) })
	go func() {
		t.h.ServeHTTP(w, req)
		w.WriteHeader(http.StatusOK)
		pw.Close()
	}()
	select {
	case <-w.ready:
		return &http.Response{StatusCode: w.status, Header: w.header, Body: pr, Request: req}, nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

type pipeResponse struct {
	header http.Header
	body   *io.PipeWriter
	status int
	once   sync.Once
	ready  chan struct{}
}

func (w *pipeResponse) Header() http.Header { return w.header }
func (w *pipeResponse) WriteHeader(status int) {
	w.once.Do(func() { w.status = status; close(w.ready) })
}
func (w *pipeResponse) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}
func (w *pipeResponse) Flush() {}

const taskID = "0193d3c0-0000-7000-8000-000000000001"

func task(status string, progress int, extra string) string {
	return fmt.Sprintf(`{"id":%q,"type":"rig","status":%q,"progress":%d,"output":null%s}`, taskID, status, progress, extra)
}

// reply is one scripted answer to GET /v2/tasks/{id}.
type reply struct {
	status     int // HTTP status; 0 means 200
	body       string
	retryAfter string
	hang       bool // no answer until the request is abandoned
}

// mockAPI records requests (with their time since the run started) and
// answers them from scripts.
type mockAPI struct {
	mu       sync.Mutex
	start    time.Time
	gets     []reply
	requests []string // "METHOD /path?query @offset"
	mux      *http.ServeMux
}

func newMockAPI() *mockAPI {
	m := &mockAPI{start: time.Now(), mux: http.NewServeMux()}
	m.mux.HandleFunc("GET /v2/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		n := m.count("GET /v2/tasks/" + taskID)
		var rep reply
		if n <= len(m.gets) {
			rep = m.gets[n-1]
		} else {
			rep = reply{status: 500, body: `{"type":"server_error","code":"internal_error","message":"unscripted"}`}
		}
		m.mu.Unlock()
		if rep.hang {
			<-r.Context().Done()
			return
		}
		if rep.retryAfter != "" {
			w.Header().Set("Retry-After", rep.retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		if rep.status != 0 {
			w.WriteHeader(rep.status)
		}
		io.WriteString(w, rep.body)
	})
	return m
}

// count is how many requests start with prefix, this one included.
func (m *mockAPI) count(prefix string) int {
	n := 0
	for _, r := range m.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (m *mockAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	line := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		line += "?" + r.URL.RawQuery
	}
	m.requests = append(m.requests, fmt.Sprintf("%s @%s", line, time.Since(m.start)))
	m.mu.Unlock()
	if got := r.Header.Get("Authorization"); got != "Bearer msy_test" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m.mux.ServeHTTP(w, r)
}

func (m *mockAPI) log() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

// runMock runs the CLI's entry point, Execute, against h with an API key and
// a fresh config dir, so the tests also prove Execute registers the commands.
// mockWait is the wait command for taskID that a run against runMock's API
// prints: MESHY_BASE_URL_V2 chose its site, so the command names it.
const mockWait = "meshy tasks wait " + taskID + " --base-url-v2 http://api.test/v2"

func runMock(t *testing.T, ctx context.Context, h http.Handler, args ...string) run {
	t.Helper()
	env := map[string]string{
		"MESHY_API_KEY":     "msy_test",
		"MESHY_BASE_URL_V2": "http://api.test/v2",
		"MESHY_CONFIG_DIR":  t.TempDir(),
		"MESHY_KEYRING":     "file", // never the real keychain
	}
	saved := newExecutor
	newExecutor = func(inv *Invocation) *exec.Executor {
		x := saved(inv) // the run's own base URL and credential
		x.Transport = handlerTransport{h}
		return x
	}
	defer func() { newExecutor = saved }()
	var out, errOut bytes.Buffer
	code := Execute(ctx, Options{
		Args:   args,
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return env[k] },
	})
	return run{code, out.String(), errOut.String()}
}

// field digs a dotted path out of a decoded envelope.
func field(v any, path string) any {
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func TestTasksGetResultIsTheTaskObject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		body := task("IN_PROGRESS", 42, `,"future_field":{"x":[1,2]}`)
		m.gets = []reply{{body: body, retryAfter: "5"}}
		r := runMock(t, t.Context(), m, "tasks", "get", taskID, "--format", "json")
		env := r.envelope(t)
		if r.code != 0 || env["command"] != "tasks.get" {
			t.Fatalf("exit %d, envelope %v", r.code, env)
		}
		got, _ := json.Marshal(field(env, "result.task"))
		var want any
		_ = json.Unmarshal([]byte(body), &want)
		wantB, _ := json.Marshal(want)
		if !bytes.Equal(got, wantB) {
			t.Errorf("result.task = %s, want the API object %s", got, wantB)
		}
	})
}

func TestTasksListPassesPagingAndKeepsTheListShape(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		m.mux.HandleFunc("GET /v2/tasks", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"data":[`+task("SUCCEEDED", 100, "")+`],"has_more":true}`)
		})
		r := runMock(t, t.Context(), m, "tasks", "list", "--page-num", "2", "--page-size", "5", "--sort-by", "+created_at", "--type", "rig", "--format", "json")
		env := r.envelope(t)
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if got := m.log(); len(got) != 1 || !strings.HasPrefix(got[0], "GET /v2/tasks?page_num=2&page_size=5&sort_by=%2Bcreated_at&type=rig ") {
			t.Errorf("requests = %v", got)
		}
		if field(env, "result.has_more") != true || len(field(env, "result.data").([]any)) != 1 {
			t.Errorf("result = %v, want {data, has_more} as the API sent it", env["result"])
		}
	})
}

func TestTasksDelete(t *testing.T) {
	cases := map[string]struct {
		status  int
		body    string
		code    int
		deleted bool
	}{
		"deleted":            {status: 200, code: 0, deleted: true},
		"running task (409)": {status: 409, body: `{"type":"conflict","code":"task_in_progress","message":"Task is IN_PROGRESS and cannot be deleted.","doc_url":null}`, code: output.ExitConflict},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				m.mux.HandleFunc("DELETE /v2/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(c.status)
					io.WriteString(w, c.body)
				})
				r := runMock(t, t.Context(), m, "tasks", "delete", taskID, "--format", "json")
				env := r.envelope(t)
				if r.code != c.code || field(env, "result.task_id") != taskID || field(env, "result.deleted") != c.deleted {
					t.Errorf("exit %d, result %v; want exit %d, deleted %v", r.code, env["result"], c.code, c.deleted)
				}
				if c.code == output.ExitConflict {
					if got := field(env, "error.recovery.command"); got != mockWait {
						t.Errorf("recovery command = %v, want tasks wait", got)
					}
					if got := field(env, "error.details.code"); got != "task_in_progress" {
						t.Errorf("details.code = %v", got)
					}
				}
			})
		})
	}
}

func TestTasksWait(t *testing.T) {
	failed := task("FAILED", 0, `,"task_error":{"message":"The model could not be rigged."}`)
	cases := map[string]struct {
		gets    []reply
		args    []string
		code    int
		errCode string
		status  any // result.task.status; nil for no task
		polls   float64
		at      []string // offsets of the GETs
		check   func(t *testing.T, env map[string]any, r run)
	}{
		"follows Retry-After to SUCCEEDED": {
			gets:   []reply{{body: task("PENDING", 0, ""), retryAfter: "10"}, {body: task("IN_PROGRESS", 50, ""), retryAfter: "5"}, {body: task("SUCCEEDED", 100, "")}},
			status: "SUCCEEDED", polls: 3, at: []string{"0s", "10s", "15s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if field(env, "result.wait.elapsed_seconds") != 15.0 || field(env, "result.next") != nil || field(env, "result.wait.timed_out") != false {
					t.Errorf("result.wait/next = %v / %v", field(env, "result.wait"), field(env, "result.next"))
				}
			},
		},
		"FAILED ends with task_failed": {
			gets: []reply{{body: failed}}, code: output.ExitGeneric, errCode: "task_failed", status: "FAILED", polls: 1, at: []string{"0s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if msg, _ := field(env, "error.message").(string); !strings.Contains(msg, "The model could not be rigged.") {
					t.Errorf("message = %q, want the task's error", msg)
				}
			},
		},
		"CANCELED ends with task_failed": {
			gets: []reply{{body: task("CANCELED", 0, "")}}, code: output.ExitGeneric, errCode: "task_failed", status: "CANCELED", polls: 1, at: []string{"0s"},
		},
		"deadline with the last status": {
			gets: []reply{{body: task("IN_PROGRESS", 10, ""), retryAfter: "5"}, {body: task("IN_PROGRESS", 20, ""), retryAfter: "5"}, {body: task("IN_PROGRESS", 30, ""), retryAfter: "5"}},
			args: []string{"--timeout", "12"}, code: output.ExitTimedOut, errCode: "timed_out", status: "IN_PROGRESS", polls: 3, at: []string{"0s", "5s", "10s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if field(env, "result.wait.elapsed_seconds") != 12.0 || field(env, "result.wait.timed_out") != true {
					t.Errorf("result.wait = %v, want timed out after exactly 12s", field(env, "result.wait"))
				}
				if field(env, "error.recovery.command") != mockWait || field(env, "result.next.wait") != mockWait {
					t.Errorf("recovery %v, next %v", field(env, "error.recovery"), field(env, "result.next"))
				}
			},
		},
		"no answer within the deadline": {
			gets: []reply{{hang: true}}, args: []string{"--timeout", "30"}, code: output.ExitTimedOut, errCode: "timed_out", polls: 0, at: []string{"0s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if field(env, "result.task_id") != taskID || field(env, "result.wait.elapsed_seconds") != 30.0 {
					t.Errorf("result = %v", env["result"])
				}
			},
		},
		"503 retried at the next poll": {
			gets:   []reply{{status: 503, body: `{"type":"service_unavailable","code":"service_unavailable","message":"busy","doc_url":null}`, retryAfter: "3"}, {body: task("SUCCEEDED", 100, "")}},
			status: "SUCCEEDED", polls: 1, at: []string{"0s", "3s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if field(env, "result.wait.failed_polls") != 1.0 || field(env, "result.wait.last_poll_error.http_status") != 503.0 {
					t.Errorf("result.wait = %v", field(env, "result.wait"))
				}
				if w, _ := env["warnings"].([]any); len(w) != 1 || field(w[0], "code") != "poll_retried" {
					t.Errorf("warnings = %v, want poll_retried", env["warnings"])
				}
			},
		},
		"404 ends the wait": {
			gets: []reply{{status: 404, body: `{"type":"not_found","code":"task_not_found","message":"Task not found","doc_url":null}`}},
			code: output.ExitNotFound, errCode: "not_found", polls: 0, at: []string{"0s"},
			check: func(t *testing.T, env map[string]any, r run) {
				if field(env, "result.task_id") != taskID || field(env, "error.details.code") != "task_not_found" {
					t.Errorf("envelope = %v", env)
				}
			},
		},
		"a body that is not a task ends the wait": {
			gets: []reply{{body: `{"data":[]}`}}, code: output.ExitGeneric, errCode: "protocol", polls: 0, at: []string{"0s"},
		},
		"--timeout 0 reads once": {
			gets: []reply{{body: task("IN_PROGRESS", 10, ""), retryAfter: "5"}}, args: []string{"--timeout", "0"},
			code: output.ExitTimedOut, errCode: "timed_out", status: "IN_PROGRESS", polls: 1, at: []string{"0s"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				m.gets = c.gets
				r := runMock(t, t.Context(), m, append([]string{"tasks", "wait", taskID, "--format", "json"}, c.args...)...)
				env := r.envelope(t)
				if r.code != c.code {
					t.Errorf("exit %d, want %d\n%s", r.code, c.code, r.stdout)
				}
				if got, _ := field(env, "error.code").(string); got != c.errCode {
					t.Errorf("error.code = %q, want %q", got, c.errCode)
				}
				if got := field(env, "result.task.status"); got != c.status {
					t.Errorf("result.task.status = %v, want %v", got, c.status)
				}
				if got := field(env, "result.wait.polls"); c.errCode != "not_found" && c.errCode != "protocol" && got != c.polls {
					t.Errorf("result.wait.polls = %v, want %v", got, c.polls)
				}
				var at []string
				for _, l := range m.log() {
					at = append(at, l[strings.LastIndex(l, "@")+1:])
				}
				if !slices.Equal(at, c.at) {
					t.Errorf("GETs at %v, want %v", at, c.at)
				}
				if c.check != nil {
					c.check(t, env, r)
				}
			})
		})
	}
}

func TestTasksWaitInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		m.gets = []reply{{body: task("IN_PROGRESS", 10, ""), retryAfter: "15"}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(7*time.Second, cancel)
		r := runMock(t, ctx, m, "tasks", "wait", taskID, "--format", "json")
		env := r.envelope(t)
		if r.code != output.ExitInterrupted || field(env, "error.code") != "interrupted" || field(env, "result.task.status") != "IN_PROGRESS" {
			t.Errorf("exit %d, envelope %v", r.code, env)
		}
		if field(env, "error.recovery.command") != mockWait {
			t.Errorf("recovery = %v", field(env, "error.recovery"))
		}
		if n := len(m.log()); n != 1 {
			t.Errorf("%d requests, want 1 (and no DELETE)", n)
		}
	})
}

// progressOf are the lines of progress on stderr: those that start with {.
// The error line and logs do not.
func progressOf(stderr string) string {
	var b strings.Builder
	for l := range strings.Lines(stderr) {
		if strings.HasPrefix(l, "{") {
			b.WriteString(l)
		}
	}
	return b.String()
}

// statusLine and acceptedLine are lines of progress as docs/scripting.md
// gives them.
func statusLine(id, status string) string {
	return fmt.Sprintf(`{"event":"status","task_id":%q,"status":%q}`+"\n", id, status)
}

func acceptedLine(id string) string {
	return fmt.Sprintf(`{"event":"accepted","task_id":%q}`+"\n", id)
}

// A wait says on stderr how the task moves: in pretty, each new status or
// percentage; in json and ndjson, a JSON line per status and nothing for a
// percentage or a read that failed. stdout stays one envelope.
func TestTasksWaitShowsProgress(t *testing.T) {
	cases := map[string]struct {
		format string
		want   string
	}{
		"pretty": {"pretty", "task " + taskID + ": PENDING 0%\ntask " + taskID + ": IN_PROGRESS 50%\ntask " + taskID + ": IN_PROGRESS 80%\ntask " + taskID + ": SUCCEEDED 100%\n"},
		"json":   {"json", statusLine(taskID, "PENDING") + statusLine(taskID, "IN_PROGRESS") + statusLine(taskID, "SUCCEEDED")},
		"ndjson": {"ndjson", statusLine(taskID, "PENDING") + statusLine(taskID, "IN_PROGRESS") + statusLine(taskID, "SUCCEEDED")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				m.gets = []reply{
					{body: task("PENDING", 0, "")}, {body: task("IN_PROGRESS", 50, "")}, {body: task("IN_PROGRESS", 50, "")},
					{status: 503, body: `{"type":"server_error","code":"unavailable","message":"later"}`},
					{body: task("IN_PROGRESS", 80, "")}, {body: task("SUCCEEDED", 100, "")},
				}
				r := runMock(t, t.Context(), m, "tasks", "wait", taskID, "--format", c.format)
				// pretty also shows the envelope's warnings there.
				if got, _, _ := strings.Cut(r.stderr, "warning: "); r.code != 0 || got != c.want {
					t.Errorf("exit %d, stderr %q, want %q", r.code, got, c.want)
				}
				if c.format == "pretty" {
					return
				}
				if env := r.envelope(t); field(env, "result.task.status") != "SUCCEEDED" || field(env, "result.wait.polls") != 5.0 {
					t.Errorf("envelope %v", env)
				}
			})
		})
	}
}

// streamHandler answers GET /v2/tasks/{id}/stream with script.
func streamHandler(m *mockAPI, script func(ctx context.Context, w io.Writer)) {
	m.mux.HandleFunc("GET /v2/tasks/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		script(r.Context(), w)
	})
}

func sse(name, data string) string { return "event:" + name + "\ndata:" + data + "\n\n" }

// lines decodes ndjson stdout.
func lines(t *testing.T, stdout string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %q is not JSON: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

func TestTasksStreamNDJSON(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		streamHandler(m, func(ctx context.Context, w io.Writer) {
			io.WriteString(w, sse("message", task("PENDING", 0, "")))
			time.Sleep(10 * time.Second)
			io.WriteString(w, ": keep-alive\n\n")
			io.WriteString(w, sse("message", task("IN_PROGRESS", 60, "")))
			time.Sleep(10 * time.Second)
			io.WriteString(w, sse("message", task("SUCCEEDED", 100, "")))
		})
		r := runMock(t, t.Context(), m, "tasks", "stream", taskID, "--format", "ndjson")
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		got := lines(t, r.stdout)
		var events []string
		for i, l := range got {
			events = append(events, fmt.Sprintf("%v:%v:%v", l["event"], l["sequence"], field(l, "result.task.status")))
			if l["command"] != "tasks.stream" || l["schema_version"] != output.SchemaVersion {
				t.Errorf("line %d = %v", i, l)
			}
		}
		want := []string{"task:1:PENDING", "task:2:IN_PROGRESS", "task:3:SUCCEEDED", "outcome:4:SUCCEEDED"}
		if !slices.Equal(events, want) {
			t.Errorf("lines = %v, want %v", events, want)
		}
		last := got[len(got)-1]
		if r.stderr != "" {
			t.Errorf("stderr %q, want none: the events are on stdout", r.stderr)
		}
		if last["ok"] != true || field(last, "result.stream.ended") != "terminal" || field(last, "result.stream.events") != 3.0 || field(last, "result.stream.elapsed_seconds") != 20.0 {
			t.Errorf("outcome = %v", last)
		}
	})
}

// Outside ndjson the events are not on stdout, so a stream shows its
// progress as a wait does.
func TestTasksStreamShowsProgressInJSON(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		streamHandler(m, func(ctx context.Context, w io.Writer) {
			for _, data := range []string{task("IN_PROGRESS", 10, ""), task("IN_PROGRESS", 60, ""), task("SUCCEEDED", 100, "")} {
				io.WriteString(w, sse("message", data))
			}
		})
		r := runMock(t, t.Context(), m, "tasks", "stream", taskID, "--format", "json")
		if want := statusLine(taskID, "IN_PROGRESS") + statusLine(taskID, "SUCCEEDED"); r.code != 0 || r.stderr != want {
			t.Errorf("exit %d, stderr %q, want %q", r.code, r.stderr, want)
		}
		if env := r.envelope(t); field(env, "result.task.status") != "SUCCEEDED" {
			t.Errorf("envelope %v", env)
		}
	})
}

func TestTasksStreamEnds(t *testing.T) {
	cases := map[string]struct {
		script  func(ctx context.Context, w io.Writer)
		args    []string
		code    int
		errCode string
		ended   string
		check   func(t *testing.T, env map[string]any)
	}{
		"FAILED": {
			script: func(ctx context.Context, w io.Writer) {
				io.WriteString(w, sse("message", task("FAILED", 0, `,"task_error":{"message":"bad mesh"}`)))
			},
			code: output.ExitGeneric, errCode: "task_failed", ended: "terminal",
		},
		"closed before a final status": {
			script: func(ctx context.Context, w io.Writer) { io.WriteString(w, sse("message", task("IN_PROGRESS", 5, ""))) },
			code:   output.ExitNetwork, errCode: "network", ended: "disconnected",
			check: func(t *testing.T, env map[string]any) {
				if field(env, "error.recovery.command") != mockWait || field(env, "result.next.wait") == nil {
					t.Errorf("recovery %v, next %v", field(env, "error.recovery"), field(env, "result.next"))
				}
			},
		},
		"silent": {
			script: func(ctx context.Context, w io.Writer) {
				io.WriteString(w, sse("message", task("IN_PROGRESS", 5, "")))
				<-ctx.Done()
			},
			args: []string{"--idle-timeout", "20"}, code: output.ExitNetwork, errCode: "network", ended: "idle_timeout",
			check: func(t *testing.T, env map[string]any) {
				if field(env, "result.stream.elapsed_seconds") != 20.0 {
					t.Errorf("elapsed = %v, want 20", field(env, "result.stream.elapsed_seconds"))
				}
			},
		},
		"deadline": {
			script: func(ctx context.Context, w io.Writer) {
				io.WriteString(w, sse("message", task("IN_PROGRESS", 5, "")))
				tick := time.NewTicker(10 * time.Second)
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
						io.WriteString(w, sse("message", task("IN_PROGRESS", 5, "")))
					}
				}
			},
			args: []string{"--timeout", "45"}, code: output.ExitTimedOut, errCode: "timed_out", ended: "timeout",
			check: func(t *testing.T, env map[string]any) {
				if field(env, "result.stream.elapsed_seconds") != 45.0 || field(env, "result.task.status") != "IN_PROGRESS" {
					t.Errorf("result = %v", env["result"])
				}
			},
		},
		"error event": {
			script: func(ctx context.Context, w io.Writer) {
				io.WriteString(w, sse("error", `{"type":"not_found","code":"task_not_found","message":"Task not found","doc_url":null,"status_code":404}`))
			},
			code: output.ExitNotFound, errCode: "not_found", ended: "error",
			check: func(t *testing.T, env map[string]any) {
				if field(env, "error.details.code") != "task_not_found" || field(env, "error.http_status") != 404.0 {
					t.Errorf("error = %v", env["error"])
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				streamHandler(m, c.script)
				r := runMock(t, t.Context(), m, append([]string{"tasks", "stream", taskID, "--format", "json"}, c.args...)...)
				env := r.envelope(t)
				if r.code != c.code || field(env, "error.code") != c.errCode || field(env, "result.stream.ended") != c.ended {
					t.Errorf("exit %d, error.code %v, ended %v; want %d, %s, %s", r.code, field(env, "error.code"), field(env, "result.stream.ended"), c.code, c.errCode, c.ended)
				}
				if field(env, "result.task_id") != taskID || env["event"] != nil {
					t.Errorf("envelope = %v, want the task id and no stream keys outside ndjson", env)
				}
				if c.check != nil {
					c.check(t, env)
				}
			})
		})
	}
}

// A failure before the stream opens is still the stream's outcome line.
func TestTasksStreamRefusedBeforeItOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		m.mux.HandleFunc("GET /v2/tasks/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"not_found","code":"route_not_found","message":"Route not found","doc_url":null}`)
		})
		r := runMock(t, t.Context(), m, "tasks", "stream", taskID, "--format", "ndjson")
		got := lines(t, r.stdout)
		if r.code != output.ExitNotFound || len(got) != 1 || got[0]["event"] != "outcome" || got[0]["sequence"] != 1.0 {
			t.Errorf("exit %d, lines %v", r.code, got)
		}
		if code := field(got[0], "error.details.code"); code != "route_not_found" {
			t.Errorf("error.details.code = %v, want route_not_found", code)
		}
		if hint := field(got[0], "error.hint"); hint != nil {
			t.Errorf("hint = %v, want none: the CLI does not guess why a documented route is missing", hint)
		}
	})
}

func TestCreateWait(t *testing.T) {
	inProgress := reply{body: task("IN_PROGRESS", 50, ""), retryAfter: "5"}
	cases := map[string]struct {
		gets     []reply
		args     []string
		code     int
		errCode  any
		status   string
		requests []string // method @offset
		statuses []string // the status lines on stderr, after the accepted line
		check    func(t *testing.T, env map[string]any)
	}{
		"SUCCEEDED": {
			gets:   []reply{inProgress, {body: task("SUCCEEDED", 100, `,"output":{"rigged_character_glb_url":"https://assets.test/r.glb"}`)}},
			status: "SUCCEEDED", requests: []string{"POST @0s", "GET @0s", "GET @5s"}, statuses: []string{"IN_PROGRESS", "SUCCEEDED"},
		},
		"FAILED": {
			gets: []reply{inProgress, {body: task("FAILED", 0, `,"task_error":{"message":"no humanoid"}`)}},
			code: output.ExitGeneric, errCode: "task_failed", status: "FAILED", requests: []string{"POST @0s", "GET @0s", "GET @5s"}, statuses: []string{"IN_PROGRESS", "FAILED"},
		},
		"--timeout is the wait's budget": {
			gets: []reply{inProgress, inProgress, inProgress, inProgress}, args: []string{"--timeout", "12"},
			code: output.ExitTimedOut, errCode: "timed_out", status: "IN_PROGRESS",
			requests: []string{"POST @0s", "GET @0s", "GET @5s", "GET @10s"}, statuses: []string{"IN_PROGRESS"},
			check: func(t *testing.T, env map[string]any) {
				if field(env, "result.wait.elapsed_seconds") != 12.0 || field(env, "result.next.wait") != mockWait {
					t.Errorf("result.wait %v, next %v; want the 12s budget spent and the wait command", field(env, "result.wait"), field(env, "result.next"))
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				m.mux.HandleFunc("POST /v2/rigging", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Retry-After", "5")
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, task("PENDING", 0, ""))
				})
				m.gets = c.gets
				args := append([]string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--format", "json"}, c.args...)
				r := runMock(t, t.Context(), m, args...)
				env := r.envelope(t)
				if r.code != c.code || field(env, "error.code") != c.errCode {
					t.Fatalf("exit %d, envelope %v", r.code, env)
				}
				// The task exists whatever the wait's outcome.
				if field(env, "result.submission.state") != "accepted" || field(env, "result.submission.task_id") != taskID || field(env, "result.task_id") != taskID {
					t.Errorf("result.submission = %v", field(env, "result.submission"))
				}
				if field(env, "result.task.status") != c.status {
					t.Errorf("result.task = %v, want status %s", field(env, "result.task"), c.status)
				}
				var requests []string
				for _, l := range m.log() {
					f := strings.Fields(l)
					requests = append(requests, f[0]+" "+f[len(f)-1])
				}
				if !slices.Equal(requests, c.requests) {
					t.Errorf("requests = %v, want %v", requests, c.requests)
				}
				progress := acceptedLine(taskID)
				for _, s := range c.statuses {
					progress += statusLine(taskID, s)
				}
				if got := progressOf(r.stderr); got != progress {
					t.Errorf("progress on stderr %q, want %q", got, progress)
				}
				if c.check != nil {
					c.check(t, env)
				}
			})
		})
	}
}

// The task's id is on stderr before the wait reads anything: a command
// killed while it waits has said which task it paid for.
func TestCreateWaitShowsTheTaskAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		m.mux.HandleFunc("POST /v2/rigging", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, task("PENDING", 0, ""))
		})
		args := []string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--format", "json"}
		// The first read never answers.
		m.gets = []reply{{hang: true}}
		r := runMock(t, t.Context(), m, append(args, "--wait", "--timeout", "5")...)
		if want := acceptedLine(taskID); r.code != output.ExitTimedOut || progressOf(r.stderr) != want {
			t.Errorf("exit %d, stderr %q, want the line %q", r.code, r.stderr, want)
		}
		// A create that does not wait prints its result at once, and no
		// progress.
		if r := runMock(t, t.Context(), m, args...); r.code != 0 || r.stderr != "" {
			t.Errorf("without --wait: exit %d, stderr %q, want none", r.code, r.stderr)
		}
	})
}

// A reader that closed stderr, such as one that wanted only the task's id,
// does not end the run: however the wait ends, the envelope still comes on
// stdout, with the exit code it has otherwise. A failure writes its error
// line to that stderr before the envelope.
func TestWaitOutlivesItsProgressReader(t *testing.T) {
	cases := map[string]struct {
		task    string
		timeout string
		code    int
		errCode string
		status  string
	}{
		"SUCCEEDED": {task("SUCCEEDED", 100, ""), "60", output.ExitOK, "", "SUCCEEDED"},
		"FAILED":    {task("FAILED", 0, `,"task_error":{"message":"no humanoid"}`), "60", output.ExitGeneric, "task_failed", "FAILED"},
		"timed out": {task("IN_PROGRESS", 50, ""), "0", output.ExitTimedOut, "timed_out", "IN_PROGRESS"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, c.task)
			})
			pr, pw, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			pr.Close()
			defer pw.Close()
			cmd := osexec.Command(os.Args[0], "tasks", "wait", taskID, "--timeout", c.timeout, "--format", "json")
			cmd.Env = append(os.Environ(), testAsCLI+"=cli")
			for k, v := range a.env(t) {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, pw
			err = cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != c.code {
				t.Fatalf("%v, want exit %d\n%s", err, c.code, out.String())
			}
			env := (run{stdout: out.String()}).envelope(t)
			if errorCode(env) != c.errCode || field(env, "result.task.status") != c.status {
				t.Errorf("envelope %v", env)
			}
		})
	}
}

// A program the CLI runs gets the stderr of the process itself, not a pipe
// in front of it: npm shows its progress on a terminal alone.
func TestChildGetsTheStderrFile(t *testing.T) {
	if got := childStream(guardStderr(os.Stderr)); got != os.Stderr {
		t.Errorf("a child gets %T, want the file", got)
	}
	var b bytes.Buffer
	if got := childStream(guardStderr(&b)); got != &b {
		t.Errorf("a child gets %T, want the writer given", got)
	}
}

func TestCreateWaitFlags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		r := runMock(t, t.Context(), m, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--timeout", "5", "--format", "json")
		if r.code != output.ExitUsage || len(m.log()) != 0 {
			t.Errorf("--timeout without --wait: exit %d after %d requests, want a usage error before sending", r.code, len(m.log()))
		}
		r = runMock(t, t.Context(), m, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--dry-run", "--format", "json")
		if r.code != 0 || field(r.envelope(t), "result.dry_run") != true || len(m.log()) != 0 {
			t.Errorf("--wait --dry-run: exit %d, %s; want the plan and nothing sent", r.code, r.stdout)
		}
	})
}

// failAfter resolves the credential n times, then fails as the resolver
// does when the stored credential is gone (a logout in another process
// between the create and the wait).
type failAfter struct {
	credential.Resolver
	n int
}

func (f *failAfter) Resolve(ctx context.Context, q credential.Query) (credential.Credential, error) {
	if f.n == 0 {
		return credential.Credential{}, auth.AuthRequired()
	}
	f.n--
	return f.Resolver.Resolve(ctx, q)
}

// A credential read that fails after the create still returns the task:
// the caller must not create it again.
func TestCreateWaitCredentialFailsAfterTheCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMockAPI()
		m.mux.HandleFunc("POST /v2/rigging", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, task("PENDING", 0, ""))
		})
		saved := newExecutor
		newExecutor = func(inv *Invocation) *exec.Executor {
			x := saved(inv)
			x.Credentials = &failAfter{Resolver: x.Credentials, n: 1}
			return x
		}
		defer func() { newExecutor = saved }()
		r := runMock(t, t.Context(), m, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--format", "json")
		env := r.envelope(t)
		// The credential error keeps its own code, exit code, hint and
		// recovery.
		if r.code != output.ExitAuth || field(env, "error.code") != "auth" || field(env, "error.hint") != auth.LoginHint || field(env, "error.recovery.action") != "login" {
			t.Fatalf("exit %d, error %v; want the credential error's auth, 3, hint and login recovery", r.code, field(env, "error"))
		}
		if field(env, "result.task_id") != taskID || field(env, "result.submission.task_id") != taskID || field(env, "result.submission.state") != "accepted" {
			t.Errorf("result = %v, want the task id and the submission", field(env, "result"))
		}
		if field(env, "result.next.wait") != mockWait {
			t.Errorf("result.next = %v, want the wait command", field(env, "result.next"))
		}
		// pretty prints only the message, on stderr as every format does.
		if !strings.Contains(r.stderr, "`"+mockWait+"`") {
			t.Errorf("stderr = %q, want the wait command for the task", r.stderr)
		}
		if got := m.log(); len(got) != 1 || !strings.HasPrefix(got[0], "POST /v2/rigging ") {
			t.Errorf("requests = %v, want the create alone", got)
		}
	})
}

// hangUp drops the connection without an answer.
func hangUp(w http.ResponseWriter) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	conn.Close()
}

// The one read of --timeout 0 failing after the server accepted the create,
// in a way a later read could get past, waits for the task: running the
// create again would create, and pay for, another task.
func TestCreateWaitSingleReadFailsAfterTheCreate(t *testing.T) {
	const id = "0193a1b2-0000-7000-8000-000000000001"
	cases := map[string]struct {
		poll    func(w http.ResponseWriter)
		save    bool // -o
		code    int
		errCode string
	}{
		"the connection drops": {poll: hangUp, code: output.ExitNetwork, errCode: "network"},
		"a 503": {
			poll: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"type":"service_unavailable","code":"service_unavailable","message":"busy","doc_url":null}`)
			},
			code: output.ExitGeneric, errCode: "server",
		},
		"a 429": {
			poll: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"type":"rate_limit_exceeded","code":"rate_limit_exceeded","message":"slow down","doc_url":null}`)
			},
			code: output.ExitRateLimit, errCode: "rate_limit",
		},
		"the connection drops, with -o": {poll: hangUp, save: true, code: output.ExitNetwork, errCode: "network"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, createdTask)
					return
				}
				c.poll(w)
			})
			args := append(slices.Clone(remesh), "--wait", "--timeout", "0")
			dir := filepath.Join(t.TempDir(), "out")
			if c.save {
				args = append(args, "-o", dir)
			}
			r := runEnv(t, a.env(t), args...)
			env := r.envelope(t)
			site := []string{"--base-url-v2", a.srv.URL + "/openapi/v2"} // MESHY_BASE_URL_V2 chose it
			wait := strings.Join(append([]string{"meshy", "tasks", "wait", id}, site...), " ")
			// The failure keeps its own code and exit code.
			if r.code != c.code || field(env, "error.code") != c.errCode {
				t.Fatalf("exit %d, error %v; want %d, %s", r.code, field(env, "error"), c.code, c.errCode)
			}
			command, _ := field(env, "error.recovery.command").(string)
			want := wait
			if c.save {
				// The wait that also saves the files where -o said.
				want = command
				if words := splitCommand(t, command); !slices.Equal(words, append([]string{"meshy", "tasks", "wait", id, "-o", dir}, site...)) {
					t.Errorf("recovery.command %q, want %s -o %s", command, wait, dir)
				}
			}
			if field(env, "error.retryable") != false || field(env, "error.recovery.action") != "wait" || command != want {
				t.Errorf("retryable %v, recovery %v; want false and a wait with %q", field(env, "error.retryable"), field(env, "error.recovery"), want)
			}
			if field(env, "result.task_id") != id || field(env, "result.submission.state") != "accepted" || field(env, "result.next.wait") != want {
				t.Errorf("result = %v, want the task id, the submission and the wait command", env["result"])
			}
			if hint := "hint: Run: " + want + "  (running the create again could create another task)\n"; !strings.Contains(r.stderr, hint) {
				t.Errorf("stderr = %q, want %q", r.stderr, hint)
			}
			posts := 0
			for _, l := range a.requests() {
				if strings.HasPrefix(l, "POST ") {
					posts++
				}
			}
			if posts != 1 {
				t.Errorf("requests = %v, want one POST", a.requests())
			}
		})
	}
}

// tasks wait creates nothing: its one read failing on a dropped connection
// can be retried as it is.
func TestTasksWaitSingleReadDropped(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { hangUp(w) })
	r := runEnv(t, a.env(t), "tasks", "wait", taskID, "--timeout", "0", "--format", "json")
	env := r.envelope(t)
	if r.code != output.ExitNetwork || field(env, "error.retryable") != true || field(env, "error.recovery.action") != "retry" {
		t.Errorf("exit %d, error %v; want 7, retryable, retry", r.code, field(env, "error"))
	}
}

func TestTimeoutFlagValues(t *testing.T) {
	cases := map[string][]string{
		"negative wait timeout":     {"tasks", "wait", taskID, "--timeout", "-1"},
		"NaN wait timeout":          {"tasks", "wait", taskID, "--timeout", "NaN"},
		"infinite wait timeout":     {"tasks", "wait", taskID, "--timeout", "+Inf"},
		"zero stream timeout":       {"tasks", "stream", taskID, "--timeout", "0"},
		"zero stream idle":          {"tasks", "stream", taskID, "--idle-timeout", "0"},
		"overflowing timeout":       {"tasks", "wait", taskID, "--timeout", "1e12"},
		"timeout that is no number": {"tasks", "wait", taskID, "--timeout", "soon"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newMockAPI()
				r := runMock(t, t.Context(), m, append(args, "--format", "json")...)
				if r.code != output.ExitUsage || len(m.log()) != 0 {
					t.Errorf("exit %d after %d requests, want a usage error before any request", r.code, len(m.log()))
				}
			})
		})
	}
}
