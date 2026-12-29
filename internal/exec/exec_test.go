package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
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

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

const testKey = "msy_test_key"

// fake is a mock API server that records every request it gets.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	got    []*recorded
	handle func(w http.ResponseWriter, r *http.Request, n int)
}

type recorded struct {
	Method, Path, Query string
	Header              http.Header
	Body                string
}

func newFake(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, n int)) *fake {
	t.Helper()
	f := &fake{t: t, handle: handle}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.got = append(f.got, &recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(b)})
		n := len(f.got)
		f.mu.Unlock()
		f.handle(w, r, n)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) requests() []*recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// executor is an executor whose API is f, whose config directory is
// fresh, and whose waits are recorded instead of slept.
func (f *fake) executor(t *testing.T, env map[string]string) (*Executor, *[]time.Duration) {
	t.Helper()
	vars := map[string]string{
		BaseURLEnv:         f.srv.URL + "/openapi/v2",
		"MESHY_API_KEY":    testKey,
		"MESHY_CONFIG_DIR": t.TempDir(),
	}
	for k, v := range env {
		vars[k] = v
	}
	getenv := func(k string) string { return vars[k] }
	x := New(getenv, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	var slept []time.Duration
	x.Sleep = func(ctx context.Context, d time.Duration) error {
		slept = append(slept, d)
		return ctx.Err()
	}
	x.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	return x, &slept
}

func command(t *testing.T, path ...string) *catalog.Command {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	c := cat.Find(path)
	if c == nil {
		t.Fatalf("no command %v", path)
	}
	return c
}

func rigRequest(url string) catalog.Request {
	return catalog.Request{Body: map[string]any{"model_url": url, "height_meters": json.Number("1.8")}}
}

func asError(t *testing.T, err error) *output.Error {
	t.Helper()
	e, ok := errors.AsType[*output.Error](err)
	if !ok {
		t.Fatalf("error %T %v is not an *output.Error", err, err)
	}
	return e
}

func journal(t *testing.T, x *Executor) []operations.Record {
	t.Helper()
	dir, err := operations.Dir(x.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	recs, bad, err := (&operations.Store{Root: dir}).List()
	if err != nil || len(bad) > 0 {
		t.Fatalf("journal: %v %v", err, bad)
	}
	return recs
}

const rigTask = `{"id":"0193a1b2-0000-7000-8000-000000000001","type":"rig","status":"PENDING","progress":0,"input":{"model_url":"https://example.com/a.glb"},"output":null}`

func TestCreateSendsOnePostAndJournalsIt(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Location", "/openapi/v2/tasks/0193a1b2-0000-7000-8000-000000000001")
		w.Header().Set("X-Request-Id", "req-1")
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ := f.executor(t, nil)
	res, warnings, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-1"})
	if err != nil || len(warnings) != 0 {
		t.Fatalf("err %v warnings %v", err, warnings)
	}
	got := f.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests, want 1", len(got))
	}
	r := got[0]
	if r.Method != "POST" || r.Path != "/openapi/v2/rigging" {
		t.Errorf("sent %s %s", r.Method, r.Path)
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey || r.Header.Get("Content-Type") != "application/json" ||
		!strings.HasPrefix(r.Header.Get("User-Agent"), "meshy-cli/") {
		t.Errorf("headers %v", r.Header)
	}
	if r.Body != `{"height_meters":1.8,"model_url":"https://example.com/a.glb"}` {
		t.Errorf("body %s", r.Body)
	}
	cr := res.(CreateResult)
	if string(cr.Task) != rigTask {
		t.Errorf("task %s", cr.Task)
	}
	if cr.Submission.State != operations.Accepted || *cr.Submission.TaskID != "0193a1b2-0000-7000-8000-000000000001" || *cr.Submission.RequestID != "req-1" {
		t.Errorf("submission %+v", cr.Submission)
	}
	recs := journal(t, x)
	if len(recs) != 1 || recs[0].State != operations.Accepted || *recs[0].TaskID != "0193a1b2-0000-7000-8000-000000000001" ||
		recs[0].Resource != "rigging.create" || recs[0].Endpoint != "/v2/rigging" || *recs[0].HTTPStatus != 202 {
		t.Fatalf("journal %+v", recs)
	}
	b, _ := json.Marshal(recs[0])
	if strings.Contains(string(b), testKey) || strings.Contains(string(b), "example.com") {
		t.Errorf("the journal holds the key or the request: %s", b)
	}
}

func TestCreateRejectedIsNotRetried(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"type":"invalid_input","code":"parameter_invalid_value","message":"height_meters must be positive","doc_url":"https://docs.meshy.ai/x"}`)
	})
	x, _ := f.executor(t, nil)
	_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
	e := asError(t, err)
	if e.Code != output.CodeValidation || e.ExitCode() != 4 || e.HTTPStatus != 400 || e.Retryable {
		t.Errorf("error %+v", e)
	}
	d := e.Details.(map[string]any)
	if d["code"] != "parameter_invalid_value" || d["type"] != "invalid_input" || *d["doc_url"].(*string) != "https://docs.meshy.ai/x" {
		t.Errorf("details %v", d)
	}
	if !strings.Contains(e.Message, "height_meters must be positive") {
		t.Errorf("message %q", e.Message)
	}
	if sub := e.Result.(CreateResult).Submission; sub.State != operations.Rejected {
		t.Errorf("submission %+v", sub)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	if recs := journal(t, x); recs[0].State != operations.Rejected || *recs[0].HTTPStatus != 400 {
		t.Errorf("journal %+v", recs[0])
	}
}

// A 5xx, a redirect, a 408, a 499, a lost response and a 2xx without a
// task id all leave the outcome unknown: exit 10, one POST, the journal at
// unknown.
func TestCreateUnknownOutcomes(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"5xx": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"type":"service_unavailable","code":"service_unavailable","message":"try later","doc_url":null}`)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		},
		// A proxy in front of the API may answer these after passing the
		// request on.
		"408": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusRequestTimeout) },
		"499": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(499) },
		"lost": func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		},
		"malformed": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `<html>gateway</html>`)
		},
		"no id": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"status":"PENDING"}`)
		},
	}
	for name, handle := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { handle(w, r) })
			x, slept := f.executor(t, nil)
			_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-u"})
			e := asError(t, err)
			if e.Code != output.CodeSubmissionUnknown || e.ExitCode() != 10 || e.Retryable {
				t.Fatalf("error %+v", e)
			}
			if e.Recovery == nil || e.Recovery.Action != "reconcile" || !strings.Contains(e.Hint, "meshy operations resolve op-u --task-id") {
				t.Errorf("recovery %+v hint %q", e.Recovery, e.Hint)
			}
			if sub := e.Result.(CreateResult).Submission; sub.State != operations.Unknown || sub.OperationID != "op-u" {
				t.Errorf("submission %+v", sub)
			}
			if n := len(f.requests()); n != 1 || len(*slept) != 0 {
				t.Errorf("%d requests and %d waits, want 1 and 0", n, len(*slept))
			}
			if recs := journal(t, x); recs[0].State != operations.Unknown {
				t.Errorf("journal %+v", recs[0])
			}
		})
	}
}

func TestCreateNotSentWhenTheServerIsUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens: connection refused
	f := newFake(t, nil)
	x, _ := f.executor(t, map[string]string{BaseURLEnv: "http://" + addr + "/openapi/v2"})
	_, _, err = x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
	e := asError(t, err)
	if e.Code != output.CodeNetwork || !strings.Contains(e.Message, "nothing was submitted") {
		t.Fatalf("error %+v", e)
	}
	if recs := journal(t, x); recs[0].State != operations.NotSubmitted {
		t.Errorf("journal %+v", recs[0])
	}
}

func TestCreateInterruptedBeforeSending(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	x, _ := f.executor(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := x.Run(ctx, command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
	e := asError(t, err)
	if e.Code != output.CodeInterrupted || e.ExitCode() != 130 {
		t.Fatalf("error %+v", e)
	}
	if recs := journal(t, x); recs[0].State != operations.NotSubmitted {
		t.Errorf("journal %+v", recs[0])
	}
}

func TestCreateInterruptedInFlightIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		cancel()
		<-r.Context().Done()
	})
	x, _ := f.executor(t, nil)
	_, _, err := x.Run(ctx, command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
	e := asError(t, err)
	if e.Code != output.CodeInterrupted || !strings.Contains(e.Message, "may or may not have created a task") {
		t.Fatalf("error %+v", e)
	}
	if recs := journal(t, x); recs[0].State != operations.Unknown {
		t.Errorf("journal %+v", recs[0])
	}
}

func TestReplay(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ := f.executor(t, nil)
	c := command(t, "rigging", "create")
	if _, _, err := x.Run(t.Context(), c, rigRequest("https://example.com/a.glb"), Options{OperationID: "op-r"}); err != nil {
		t.Fatal(err)
	}

	t.Run("same request returns the recorded task without sending", func(t *testing.T) {
		res, warnings, err := x.Run(t.Context(), c, rigRequest("https://example.com/a.glb"), Options{OperationID: "op-r"})
		if err != nil {
			t.Fatal(err)
		}
		cr := res.(CreateResult)
		if cr.Task != nil || !cr.Submission.Replayed || *cr.Submission.TaskID != "0193a1b2-0000-7000-8000-000000000001" {
			t.Errorf("result %+v", cr)
		}
		if len(warnings) != 1 || warnings[0].Code != "operation_replayed" {
			t.Errorf("warnings %v", warnings)
		}
	})
	t.Run("a different request under the same id is refused", func(t *testing.T) {
		_, _, err := x.Run(t.Context(), c, rigRequest("https://example.com/b.glb"), Options{OperationID: "op-r"})
		e := asError(t, err)
		if e.Code != output.CodeOperationConflict || e.ExitCode() != 2 || !strings.Contains(e.Message, "payload") {
			t.Fatalf("error %+v", e)
		}
		if got := e.Result.(map[string]any)["conflict"]; !slices.Equal(got.([]string), []string{"payload"}) {
			t.Errorf("conflict %v", got)
		}
	})
	t.Run("another key under the same id is refused", func(t *testing.T) {
		y, _ := f.executor(t, map[string]string{"MESHY_API_KEY": "msy_other", "MESHY_CONFIG_DIR": dirOf(t, x)})
		_, _, err := y.Run(t.Context(), c, rigRequest("https://example.com/a.glb"), Options{OperationID: "op-r"})
		if e := asError(t, err); e.Code != output.CodeOperationConflict || !strings.Contains(e.Message, "credential") {
			t.Fatalf("error %+v", e)
		}
	})
	t.Run("another command under the same id is refused", func(t *testing.T) {
		req := catalog.Request{Body: map[string]any{"model_url": "https://example.com/a.glb"}}
		_, _, err := x.Run(t.Context(), command(t, "remesh", "create"), req, Options{OperationID: "op-r"})
		if e := asError(t, err); e.Code != output.CodeOperationConflict || !strings.Contains(e.Message, "resource") {
			t.Fatalf("error %+v", e)
		}
	})
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func dirOf(t *testing.T, x *Executor) string {
	t.Helper()
	return x.Getenv("MESHY_CONFIG_DIR")
}

func TestReplayOfAnUnsettledOrRefusedRecord(t *testing.T) {
	for _, tc := range []struct {
		state operations.State
		code  output.Code
	}{
		{operations.Unknown, output.CodeSubmissionUnknown},
		{operations.Started, output.CodeSubmissionUnknown},
		{operations.Rejected, output.CodeOperationConflict},
		{operations.NotSubmitted, output.CodeOperationConflict},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			x, _ := f.executor(t, nil)
			c := command(t, "rigging", "create")
			x.Run(t.Context(), c, rigRequest("https://example.com/a.glb"), Options{OperationID: "op-s"})
			dir, _ := operations.Dir(x.Getenv)
			if _, err := (&operations.Store{Root: dir}).Update("op-s", operations.Patch{State: tc.state}); err != nil {
				t.Fatal(err)
			}
			_, _, err := x.Run(t.Context(), c, rigRequest("https://example.com/a.glb"), Options{OperationID: "op-s"})
			if e := asError(t, err); e.Code != tc.code || !strings.Contains(e.Message, "op-s") {
				t.Fatalf("error %+v", e)
			}
			if n := len(f.requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
		})
	}
}

func TestCreateRefusedWhenTheJournalCannotBeWritten(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	x, _ := f.executor(t, map[string]string{"MESHY_CONFIG_DIR": file})
	_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
	e := asError(t, err)
	if e.Code != output.CodeLocalIO || e.ExitCode() != 11 || !strings.Contains(e.Message, "nothing was submitted") {
		t.Fatalf("error %+v", e)
	}
	if !strings.HasPrefix(e.Hint, "Set MESHY_STATE_DIR to a directory") {
		t.Errorf("hint %q", e.Hint)
	}
}

// A journal that cannot be written is moved only when it has no record of
// the create: a journal elsewhere would not know that the --operation-id was
// sent, and would send it again.
func TestHintForAJournalThatCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permissions as a non-root user")
	}
	for name, tc := range map[string]struct {
		id     string
		locked string // the directory without access, under the config directory
		mode   os.FileMode
		move   bool
	}{
		"no --operation-id":                      {"", "operations/locks", 0o500, true},
		"an id without a record":                 {"op-new", "operations/locks", 0o500, true},
		"a recorded id":                          {"op-old", "operations/locks", 0o500, false},
		"an id in a journal not to be looked at": {"op-new", ".", 0o000, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, rigTask)
			})
			x, _ := f.executor(t, nil)
			create := func(id string) error {
				_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: id})
				return err
			}
			if err := create("op-old"); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(dirOf(t, x), tc.locked)
			os.Chmod(dir, tc.mode)
			defer os.Chmod(dir, 0o700)
			e := asError(t, create(tc.id))
			if e.Code != output.CodeLocalIO || len(f.requests()) != 1 {
				t.Fatalf("error %+v after %d requests; want local_io and nothing sent", e, len(f.requests()))
			}
			if move := strings.HasPrefix(e.Hint, "Set MESHY_STATE_DIR to a directory"); move != tc.move {
				t.Errorf("hint %q; suggests moving the journal: %v, want %v", e.Hint, move, tc.move)
			}
			if tc.move && (!strings.Contains(e.Hint, "for new creates") || !strings.Contains(e.Hint, "keep earlier recorded operation IDs on the original journal")) {
				t.Errorf("hint %q should scope MESHY_STATE_DIR to new creates and keep earlier IDs on the original journal", e.Hint)
			}
			if !tc.move && !strings.Contains(e.Hint, "record of operation "+tc.id) {
				t.Errorf("hint %q does not name the operation", e.Hint)
			}
		})
	}
}

func TestGetRetries(t *testing.T) {
	cases := []struct {
		name     string
		statuses []int
		header   string
		wantN    int
		wantWait []time.Duration
		wantOK   bool
	}{
		{"5xx then success", []int{503, 502, 200}, "", 3, []time.Duration{time.Second, 2 * time.Second}, true},
		{"429 waits Retry-After", []int{429, 200}, "7", 2, []time.Duration{7 * time.Second}, true},
		{"too long a Retry-After is not waited", []int{429, 200}, "120", 1, nil, false},
		{"gives up after three tries", []int{500, 500, 500, 200}, "", 3, []time.Duration{time.Second, 2 * time.Second}, false},
		{"4xx is not retried", []int{404, 200}, "", 1, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(tc.statuses[n-1])
				io.WriteString(w, `{"balance":10}`)
			})
			x, slept := f.executor(t, nil)
			res, warnings, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
			if n := len(f.requests()); n != tc.wantN {
				t.Errorf("%d requests, want %d", n, tc.wantN)
			}
			if !slices.Equal(*slept, tc.wantWait) {
				t.Errorf("waited %v, want %v", *slept, tc.wantWait)
			}
			if tc.wantOK {
				if err != nil || string(res.(json.RawMessage)) != `{"balance":10}` || len(warnings) != len(tc.wantWait) {
					t.Fatalf("res %s warnings %v err %v", res, warnings, err)
				}
				return
			}
			e := asError(t, err)
			if len(e.Warnings) != len(tc.wantWait) {
				t.Errorf("warnings %v", e.Warnings)
			}
		})
	}
}

func TestGetRetriesNetworkFailures(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n < 3 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		io.WriteString(w, `{"balance":1}`)
	})
	x, slept := f.executor(t, nil)
	_, warnings, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
	if err != nil || len(warnings) != 2 || warnings[0].Code != "request_retried" || len(*slept) != 2 {
		t.Fatalf("err %v warnings %v slept %v", err, warnings, *slept)
	}
}

func TestGetNetworkFailureAfterRetries(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	x, _ := f.executor(t, nil)
	_, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
	if e := asError(t, err); e.Code != output.CodeNetwork || e.ExitCode() != 7 || !e.Retryable || len(f.requests()) != 3 {
		t.Fatalf("error %+v after %d requests", e, len(f.requests()))
	}
}

func TestDeleteIsSentOnce(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusServiceUnavailable) })
	x, _ := f.executor(t, nil)
	req := catalog.Request{Path: map[string]string{"id": "0193a1b2-0000-7000-8000-000000000001"}}
	_, _, err := x.Run(t.Context(), command(t, "tasks", "delete"), req, Options{})
	if e := asError(t, err); e.Code != output.CodeServer || len(f.requests()) != 1 {
		t.Fatalf("error %+v after %d requests", e, len(f.requests()))
	}
	if p := f.requests()[0].Path; p != "/openapi/v2/tasks/0193a1b2-0000-7000-8000-000000000001" {
		t.Errorf("path %s", p)
	}
}

func TestEmptyResponseIsNull(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {})
	x, _ := f.executor(t, nil)
	req := catalog.Request{Path: map[string]string{"id": "x"}}
	res, _, err := x.Run(t.Context(), command(t, "tasks", "delete"), req, Options{})
	if err != nil || res != nil {
		t.Fatalf("res %v err %v", res, err)
	}
}

func TestResponseErrors(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
		code       output.Code
		detail     string
		hint       string
	}{
		{"route not found", `{"type":"not_found","code":"route_not_found","message":"no route","doc_url":null}`, 404, output.CodeNotFound, "route_not_found", ""},
		{"task not found", `{"type":"not_found","code":"task_not_found","message":"no task","doc_url":null}`, 404, output.CodeNotFound, "task_not_found", ""},
		{"bad key", `{"type":"authentication_error","code":"api_key_invalid","message":"bad key","doc_url":null}`, 401, output.CodeAuth, "api_key_invalid", "MESHY_API_KEY was rejected"},
		{"credits", `{"type":"insufficient_credits","code":"insufficient_credits","message":"no credits","doc_url":null}`, 402, output.CodeCredit, "insufficient_credits", "meshy balance get"},
		{"plan", `{"type":"permission_denied","code":"plan_upgrade_required","message":"upgrade your plan","doc_url":null}`, 402, output.CodeCredit, "plan_upgrade_required", "needs a higher plan, and credits do not lift that (plans: https://www.meshy.ai/pricing)"},
		{"rate", `{"type":"rate_limited","code":"rate_limit_exceeded","message":"slow down","doc_url":null}`, 429, output.CodeRateLimit, "rate_limit_exceeded", "wait before retrying"},
		{"conflict", `{"type":"conflict","code":"task_in_progress","message":"running","doc_url":null}`, 409, output.CodeConflict, "task_in_progress", "still running"},
		{"address", `{"type":"permission_denied","code":"ip_not_authorized","message":"ip","doc_url":null}`, 403, output.CodeAuth, "ip_not_authorized", "not in the API key's IP allowlist"},
		{"scope", `{"type":"permission_denied","code":"scope_not_granted","message":"lacks","doc_url":null,"required_scopes":["task:task:create"]}`, 403, output.CodeAuth, "scope_not_granted",
			"The API key lacks a permission this request needs (task:task:create): use a key with that access, or give it to this one with Edit access"},
		{"scopes", `{"type":"permission_denied","code":"scope_not_granted","message":"lacks","doc_url":null,"required_scopes":["task:task:create","task:task:read"]}`, 403, output.CodeAuth, "scope_not_granted",
			"The API key lacks permissions this request needs (task:task:create, task:task:read)"},
		{"team", `{"type":"permission_denied","code":"team_access_denied","message":"team","doc_url":null}`, 403, output.CodeAuth, "team_access_denied", "not a member of the team"},
		{"account", `{"type":"permission_denied","code":"access_denied","message":"banned","doc_url":null}`, 403, output.CodeAuth, "access_denied", "sending the same request again does not change that"},
		{"plan, a 403", `{"type":"permission_denied","code":"plan_upgrade_required","message":"upgrade your plan","doc_url":null}`, 403, output.CodeCredit, "plan_upgrade_required", "needs a higher plan, and credits do not lift that"},
		{"moderation", `{"type":"invalid_input","code":"moderation_blocked","message":"blocked","doc_url":null}`, 400, output.CodeValidation, "moderation_blocked", "change the prompt, image or video in the request"},
		{"moderation, a 403", `{"type":"invalid_input","code":"moderation_blocked_nsfw","message":"blocked","doc_url":null}`, 403, output.CodeValidation, "moderation_blocked_nsfw", "change the prompt, image or video in the request"},
		{"IP filtering", `{"type":"invalid_input","code":"moderation_blocked_ip_filtering","message":"blocked","doc_url":null}`, 403, output.CodeValidation, "moderation_blocked_ip_filtering", "ask your organization's administrator"},
		{"input task, a 403", `{"type":"invalid_input","code":"input_task_unsupported","message":"task","doc_url":null}`, 403, output.CodeValidation, "input_task_unsupported", ""},
		{"a 403 that names nothing", `{"message":"Account is banned"}`, 403, output.CodeServer, "", ""},
		{"a 403 with a code alone", `{"message":"limited","code":"scope_not_granted"}`, 403, output.CodeAuth, "scope_not_granted", "The API key lacks a permission this request needs: "},
		{"message only", `{"message":"Invalid API key"}`, 401, output.CodeAuth, "", "MESHY_API_KEY was rejected"},
		{"not json", `<html>bad gateway</html>`, 400, output.CodeValidation, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := Call{Method: "GET", Path: "/v2/tasks/x"}
			e := ResponseError(call, &Response{Status: tc.status, Header: http.Header{}, Body: []byte(tc.body)}, credentialFromEnv(), SpecRoute)
			if e.Code != tc.code || e.HTTPStatus != tc.status {
				t.Errorf("error %+v", e)
			}
			d, _ := e.Details.(map[string]any)
			if tc.detail != "" && d["code"] != tc.detail {
				t.Errorf("details %v", e.Details)
			}
			if tc.detail == "" && d["code"] != nil {
				t.Errorf("details %v", e.Details)
			}
			if tc.name == "not json" && d["body"] != "<html>bad gateway</html>" {
				t.Errorf("details %v", e.Details)
			}
			if tc.name == "message only" && !strings.HasSuffix(e.Message, ": Invalid API key") {
				t.Errorf("message %q", e.Message)
			}
			if !strings.Contains(e.Hint, tc.hint) || (tc.hint == "" && e.Hint != "") {
				t.Errorf("hint %q, want %q", e.Hint, tc.hint)
			}
			switch tc.name {
			case "credits":
				if e.Recovery == nil || e.Recovery.Action != "top_up" || e.Recovery.Command != "meshy balance get" {
					t.Errorf("recovery %+v, want top_up with meshy balance get", e.Recovery)
				}
			case "scope", "scopes", "address", "team", "account", "moderation", "moderation, a 403", "IP filtering":
				// Neither signing in nor trying again helps an API key.
				if e.Recovery != nil || e.Retryable {
					t.Errorf("recovery %+v, retryable %v; want neither", e.Recovery, e.Retryable)
				}
			case "plan", "plan, a 403":
				// Credits do not lift a plan's limit: neither a top-up nor
				// the balance is suggested.
				if e.Recovery != nil || strings.Contains(e.Hint, "balance") || strings.Contains(e.Hint, "credit pack") {
					t.Errorf("recovery %+v, hint %q; want no top-up and no balance check", e.Recovery, e.Hint)
				}
			}
		})
	}
	scoped := ResponseError(Call{Method: "POST", Path: "/v2/remesh"}, &Response{Status: 403, Body: []byte(`{"type":"permission_denied","code":"scope_not_granted","message":"lacks","required_scopes":["task:task:create"]}`)}, credentialFromEnv(), SpecRoute)
	if d, _ := scoped.Details.(map[string]any); fmt.Sprint(d["required_scopes"]) != "[task:task:create]" {
		t.Errorf("details %v, want the missing permissions in required_scopes", scoped.Details)
	}
	typed := ResponseError(Call{Method: "GET", Path: "/v2/nope"}, &Response{Status: 404, Body: []byte(`{"type":"not_found","code":"route_not_found","message":"x","doc_url":null}`)}, credentialFromEnv(), TypedRoute)
	if typed.Hint != "No such v2 route: check the method and path against the API reference." {
		t.Errorf("typed route hint %q", typed.Hint)
	}
	// Only a missing route gets the path hint: a typed path to a missing task
	// is a task_not_found, and the path is right.
	typedTask := ResponseError(Call{Method: "GET", Path: "/v2/tasks/x"}, &Response{Status: 404, Body: []byte(`{"type":"not_found","code":"task_not_found","message":"x","doc_url":null}`)}, credentialFromEnv(), TypedRoute)
	if typedTask.Hint != "" {
		t.Errorf("typed task_not_found hint %q, want none", typedTask.Hint)
	}
	if got := catalogRefreshCommand("https://user:secret@api.meshy.cn/openapi/v2?token=tok", "work 'cn'", "work 'cn'"); strings.Contains(got, "secret") || strings.Contains(got, "tok") || !strings.Contains(got, "--base-url-v2 https://api.meshy.cn/openapi/v2 --profile ") {
		t.Errorf("catalogRefreshCommand = %q; want sanitized base and quoted profile without secrets", got)
	}
	if want := "meshy catalog refresh --base-url-v2 " + files.BaseWord("http://[::1]:8080/openapi/v2"); catalogRefreshCommand("http://[::1]:8080/openapi/v2", "", "") != want {
		t.Errorf("IPv6 refresh command = %q, want %q", catalogRefreshCommand("http://[::1]:8080/openapi/v2", "", ""), want)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		t.Error("redirect followed")
	})
	x, _ := f.executor(t, nil)
	_, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
	if e := asError(t, err); e.HTTPStatus != 302 {
		t.Fatalf("error %+v", e)
	}
}

func TestDryRunSendsNothingAndNeedsNoKey(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	x, _ := f.executor(t, map[string]string{"MESHY_API_KEY": ""})
	req := rigRequest("https://example.com/a.glb")
	req.Header = map[string]any{"X-Meshy-Metadata": "user=a"}
	res, _, err := x.Run(t.Context(), command(t, "rigging", "create"), req, Options{DryRun: true, OperationID: "op-d"})
	if err != nil {
		t.Fatal(err)
	}
	p := res.(Plan)
	if !p.DryRun || p.Request.Method != "POST" || p.Request.URL != f.srv.URL+"/openapi/v2/rigging" ||
		p.Request.Headers["X-Meshy-Metadata"] != "user=a" || string(p.Request.Body) != `{"height_meters":1.8,"model_url":"https://example.com/a.glb"}` || p.Note != PlanNote {
		t.Errorf("plan %+v", p)
	}
	if recs := journal(t, x); len(recs) != 0 {
		t.Errorf("journal %+v", recs)
	}
}

func TestQueryAndPathEncoding(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { io.WriteString(w, `{"data":[],"has_more":false}`) })
	x, _ := f.executor(t, nil)
	req := catalog.Request{Query: map[string]any{"sort_by": "+created_at", "page_size": json.Number("5")}}
	if _, _, err := x.Run(t.Context(), command(t, "tasks", "list"), req, Options{}); err != nil {
		t.Fatal(err)
	}
	if q := f.requests()[0].Query; q != "page_size=5&sort_by=%2Bcreated_at" {
		t.Errorf("query %s", q)
	}
}

func TestValidationStopsBeforeAnything(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	x, _ := f.executor(t, map[string]string{"MESHY_API_KEY": ""})
	req := catalog.Request{Body: map[string]any{"model_url": "https://example.com/a.glb", "input_task_id": "t"}}
	_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), req, Options{})
	if e := asError(t, err); e.Code != output.CodeUsage {
		t.Fatalf("error %+v", e)
	}
}

func TestNoKeyIsAnAuthError(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	x, _ := f.executor(t, map[string]string{"MESHY_API_KEY": "  "})
	_, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
	if e := asError(t, err); e.Code != output.CodeAuth || e.ExitCode() != 3 {
		t.Fatalf("error %+v", e)
	}
}

func TestBaseURL(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
		bad  bool
	}{
		{nil, "https://api.meshy.ai/openapi/v2", false},
		{map[string]string{RegionEnv: "cn"}, "https://api.meshy.cn/openapi/v2", false},
		{map[string]string{RegionEnv: "mars"}, "", true},
		{map[string]string{BaseURLEnv: "https://staging.example/openapi/v2/", RegionEnv: "cn"}, "https://staging.example/openapi/v2", false},
		{map[string]string{BaseURLEnv: "ftp://x/openapi/v2"}, "", true},
		{map[string]string{BaseURLEnv: "https://user:pw@x/openapi/v2"}, "", true},
	}
	for _, tc := range cases {
		got, err := BaseURL(func(k string) string { return tc.env[k] })
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("%v: %q %v", tc.env, got, err)
		}
		if err != nil && asError(t, err).Code != output.CodeUsage {
			t.Errorf("%v: %v", tc.env, err)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "3")
	if d, ok := RetryAfter(h); !ok || d != 3*time.Second {
		t.Errorf("seconds: %v %v", d, ok)
	}
	h.Set("Retry-After", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	if d, ok := RetryAfter(h); !ok || d != 0 {
		t.Errorf("past date: %v %v", d, ok)
	}
	h.Set("Retry-After", "soon")
	if _, ok := RetryAfter(h); ok {
		t.Error("garbage accepted")
	}
}

func credentialFromEnv() credential.Credential {
	return credential.Credential{Secret: testKey, Kind: credential.APIKey, Source: credential.SourceEnv}
}

func TestDotPathArgumentsAreRefused(t *testing.T) {
	for _, id := range []string{".", ".."} {
		_, err := BuildCall(command(t, "tasks", "get"), catalog.Request{Path: map[string]string{"id": id}})
		if e := asError(t, err); e.Code != output.CodeUsage {
			t.Errorf("%q: %+v", id, e)
		}
	}
	call, err := BuildCall(command(t, "tasks", "get"), catalog.Request{Path: map[string]string{"id": "../../v1/balance"}})
	if err != nil || call.Path != "/v2/tasks/..%2F..%2Fv1%2Fbalance" {
		t.Errorf("path %q %v", call.Path, err)
	}
}

// A create the caller named with --operation-id and the server did not
// take pins that id: the error must not invite running it again as is.
func TestRefusedCreateUnderAnOperationID(t *testing.T) {
	unreachable := func(t *testing.T) string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
		return "http://" + ln.Addr().String() + "/openapi/v2"
	}
	tooMany := func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"type":"rate_limited","code":"pending_task_limit_reached","message":"too many","doc_url":null}`)
	}
	cases := map[string]struct {
		handle      func(w http.ResponseWriter, r *http.Request, n int)
		unreachable bool
		id          string
		retryable   bool
		recovery    string
		releaseHint bool
	}{
		"429 without an id":      {handle: tooMany, retryable: true, recovery: "wait"},
		"429 under an id":        {handle: tooMany, id: "op-429", recovery: "release_operation", releaseHint: true},
		"not sent without an id": {unreachable: true, retryable: true, recovery: "retry"},
		"not sent under an id":   {unreachable: true, id: "op-ns", recovery: "release_operation", releaseHint: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { tc.handle(w, r, n) })
			env := map[string]string{}
			if tc.unreachable {
				env[BaseURLEnv] = unreachable(t)
			}
			x, _ := f.executor(t, env)
			_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: tc.id})
			e := asError(t, err)
			if e.Retryable != tc.retryable || e.Recovery == nil || e.Recovery.Action != tc.recovery {
				t.Fatalf("retryable %v recovery %+v, want %v %s", e.Retryable, e.Recovery, tc.retryable, tc.recovery)
			}
			release := "meshy operations resolve " + tc.id + " --not-created"
			if tc.releaseHint && (e.Recovery.Command != release || !strings.Contains(e.Hint, release)) {
				t.Errorf("recovery %+v hint %q, want %q", e.Recovery, e.Hint, release)
			}
			if !tc.releaseHint && strings.Contains(e.Hint, "operations resolve") {
				t.Errorf("hint %q names a release without an operation id", e.Hint)
			}
			if tc.id == "" {
				return
			}
			// And running it again under the id is indeed refused.
			_, _, err = x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: tc.id})
			if e := asError(t, err); e.Code != output.CodeOperationConflict {
				t.Errorf("rerun under the same id: %+v", e)
			}
		})
	}
}

// The server created the task but the journal cannot record it: the run
// fails as local_io, never as an unknown submission, and keeps the task.
func TestAcceptedButTheJournalCannotRecordIt(t *testing.T) {
	var x *Executor
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		// Turn the record into a directory while the request is in
		// flight, so the journal update after the response fails.
		record := filepath.Join(dirOf(t, x), "operations", "op-j.json")
		if err := os.Remove(record); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(record, 0o700); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ = f.executor(t, nil)
	_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-j"})
	e := asError(t, err)
	if e.Code != output.CodeLocalIO || e.ExitCode() != 11 {
		t.Fatalf("error %+v", e)
	}
	cr := e.Result.(CreateResult)
	if string(cr.Task) != rigTask || cr.Submission.State != operations.Accepted || *cr.Submission.TaskID != "0193a1b2-0000-7000-8000-000000000001" {
		t.Errorf("result %+v", cr)
	}
	if !strings.Contains(e.Hint, "meshy operations resolve op-j --task-id 0193a1b2-0000-7000-8000-000000000001") {
		t.Errorf("hint %q", e.Hint)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// Text to 3D can answer a create with {"result": "<id>"} alone: the task
// exists, and its id is recorded.
func TestCreateAcceptsATaskIDInResult(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"result":"0193a1b2-0000-7000-8000-000000000003"}`)
	})
	x, _ := f.executor(t, nil)
	req := catalog.Request{Body: map[string]any{"mode": "preview", "prompt": "a lamp"}}
	res, _, err := x.Run(t.Context(), command(t, "text-to-3d", "create"), req, Options{OperationID: "op-t3d"})
	if err != nil {
		t.Fatal(err)
	}
	if sub := res.(CreateResult).Submission; sub.State != operations.Accepted || *sub.TaskID != "0193a1b2-0000-7000-8000-000000000003" {
		t.Fatalf("submission %+v", sub)
	}
	res, _, err = x.Run(t.Context(), command(t, "text-to-3d", "create"), req, Options{OperationID: "op-t3d"})
	if err != nil || *res.(CreateResult).Submission.TaskID != "0193a1b2-0000-7000-8000-000000000003" || len(f.requests()) != 1 {
		t.Errorf("replay: %+v %v after %d requests", res, err, len(f.requests()))
	}
}

// truncated429 answers with a 429 whose body breaks off before its
// declared length.
func truncated429(w http.ResponseWriter, r *http.Request, n int) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	buf.WriteString("HTTP/1.1 429 Too Many Requests\r\nRetry-After: 120\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"type\":\"rate_")
	buf.Flush()
	conn.Close()
}

// The status line of a refusal stands when its body breaks off: a GET does
// not retry past the Retry-After limit, and a create is rejected, not of
// unknown outcome.
func TestARefusalWhoseBodyBreaksOff(t *testing.T) {
	t.Run("GET", func(t *testing.T) {
		f := newFake(t, truncated429)
		x, slept := f.executor(t, nil)
		_, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
		e := asError(t, err)
		if e.Code != output.CodeRateLimit || e.HTTPStatus != 429 || e.Details.(map[string]any)["retry_after_seconds"] != 120 {
			t.Errorf("error %+v", e)
		}
		if n := len(f.requests()); n != 1 || len(*slept) != 0 {
			t.Errorf("%d requests, %d waits; want 1 and 0", n, len(*slept))
		}
	})
	t.Run("create", func(t *testing.T) {
		f := newFake(t, truncated429)
		x, _ := f.executor(t, nil)
		_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
		if e := asError(t, err); e.Code != output.CodeRateLimit || e.Result.(CreateResult).Submission.State != operations.Rejected {
			t.Errorf("error %+v", e)
		}
		if recs := journal(t, x); recs[0].State != operations.Rejected {
			t.Errorf("journal %+v", recs[0])
		}
	})
}

// cancelAfterHeaders cancels the run once the response headers are in, so
// the body is read after Ctrl-C.
type cancelAfterHeaders struct {
	base   http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(r)
	c.cancel()
	return resp, err
}

// stalled429 sends a 429's headers and then holds the body back.
func stalled429(done <-chan struct{}) func(w http.ResponseWriter, r *http.Request, n int) {
	return func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusTooManyRequests)
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}
}

// Ctrl-C while a refusal's body is arriving is an interruption (exit 130),
// not the refusal.
func TestCtrlCWhileARefusalArrives(t *testing.T) {
	for name, path := range map[string][]string{"GET": {"balance", "get"}, "create": {"rigging", "create"}} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			defer close(done)
			f := newFake(t, stalled429(done))
			x, _ := f.executor(t, nil)
			ctx, cancel := context.WithCancel(t.Context())
			x.Transport = cancelAfterHeaders{http.DefaultTransport, cancel}
			req := catalog.Request{}
			if name == "create" {
				req = rigRequest("https://example.com/a.glb")
			}
			_, _, err := x.Run(ctx, command(t, path...), req, Options{})
			if e := asError(t, err); e.Code != output.CodeInterrupted || e.ExitCode() != 130 {
				t.Fatalf("error %+v", e)
			}
		})
	}
}
