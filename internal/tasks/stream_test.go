package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func taskEvent(status string) string {
	return "event:message\ndata:{\"id\":\"t-1\",\"type\":\"rig\",\"status\":\"" + status + "\",\"progress\":10}\n\n"
}

// largestSelectionEvent is a final model-edit task whose input echoes the
// largest selection the API takes: 500,000 face indices of a 4,000,000-face
// model, about 4 MB.
func largestSelectionEvent() string {
	indices := strings.TrimSuffix(strings.Repeat("3999999,", 500_000), ",")
	return "event:message\ndata:{\"id\":\"t-1\",\"type\":\"model-edit\",\"status\":\"SUCCEEDED\",\"progress\":100," +
		"\"input\":{\"input_task_id\":\"t-0\",\"prompt\":\"make the handle longer\",\"selection_face_indices\":[" + indices + "]}," +
		"\"model_urls\":{\"glb\":\"https://assets.example/t-1/model.glb\"}}\n\n"
}

// paddedTaskEvent is a final task event whose data is n bytes, a long prompt
// in its input making up the size.
func paddedTaskEvent(n int) string {
	head := `{"id":"t-1","type":"model-edit","status":"SUCCEEDED","input":{"prompt":"`
	tail := `"}}`
	return "event:message\ndata:" + head + strings.Repeat("x", n-len(head)-len(tail)) + tail + "\n\n"
}

// pipeOpen is an Open whose response body script writes, in the same bubble.
// As with net/http, canceling the request's context aborts a blocked read.
// script returning closes the body cleanly; to hang, it waits on ctx.
func pipeOpen(contentType string, script func(ctx context.Context, w *io.PipeWriter)) Open {
	return func(ctx context.Context) (*http.Response, error) {
		pr, pw := io.Pipe()
		context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
		go func() {
			script(ctx, pw)
			pw.Close()
		}()
		h := http.Header{}
		h.Set("Content-Type", contentType)
		return &http.Response{StatusCode: 200, Header: h, Body: pr}, nil
	}
}

func write(w io.Writer, s string) { _, _ = io.WriteString(w, s) }

// every writes s each period until ctx ends.
func every(ctx context.Context, w io.Writer, period time.Duration, s string) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			write(w, s)
		}
	}
}

var defaultFollow = FollowOptions{Timeout: 10 * time.Minute, IdleTimeout: 15 * time.Second}

func TestFollowEnds(t *testing.T) {
	cases := map[string]struct {
		script     func(ctx context.Context, w *io.PipeWriter)
		end        End
		after      time.Duration // since the start, exact in the bubble
		lastStatus string        // "" for no task
		errCode    output.Code   // "" for no error
	}{
		"final status": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("PENDING"))
				time.Sleep(5 * time.Second)
				write(w, taskEvent("IN_PROGRESS"))
				time.Sleep(5 * time.Second)
				write(w, taskEvent("SUCCEEDED"))
				<-ctx.Done()
			},
			end: EndTerminal, after: 10 * time.Second, lastStatus: "SUCCEEDED",
		},
		"keep-alives reset the idle timer": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				for range 5 {
					time.Sleep(10 * time.Second)
					write(w, ": keep-alive\n")
				}
				write(w, taskEvent("FAILED"))
				<-ctx.Done()
			},
			end: EndTerminal, after: 50 * time.Second, lastStatus: "FAILED",
		},
		"repeated task events reset the idle timer": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				for range 6 {
					write(w, taskEvent("IN_PROGRESS"))
					time.Sleep(10 * time.Second)
				}
				write(w, taskEvent("SUCCEEDED"))
				<-ctx.Done()
			},
			end: EndTerminal, after: 60 * time.Second, lastStatus: "SUCCEEDED",
		},
		"silence": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				time.Sleep(3 * time.Second)
				write(w, ": keep-alive\n")
				<-ctx.Done()
			},
			end: EndIdleTimeout, after: 18 * time.Second, lastStatus: "IN_PROGRESS",
		},
		"total timeout despite keep-alives": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				every(ctx, w, 10*time.Second, ": keep-alive\n")
			},
			end: EndTimeout, after: 10 * time.Minute, lastStatus: "IN_PROGRESS",
		},
		"server closes before a final status": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				time.Sleep(time.Second)
			},
			end: EndDisconnected, after: time.Second, lastStatus: "IN_PROGRESS", errCode: output.CodeNetwork,
		},
		"connection drops": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				time.Sleep(time.Second)
				w.CloseWithError(io.ErrUnexpectedEOF)
			},
			end: EndDisconnected, after: time.Second, lastStatus: "IN_PROGRESS", errCode: output.CodeNetwork,
		},
		"closes with a final event and no blank line": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, strings.TrimSuffix(taskEvent("SUCCEEDED"), "\n\n"))
			},
			end: EndTerminal, lastStatus: "SUCCEEDED",
		},
		"closes without a task": {
			script: func(ctx context.Context, w *io.PipeWriter) { write(w, ": hello\n\n") },
			end:    EndProtocol, errCode: output.CodeProtocol,
		},
		"event that is not a task": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, "event:message\ndata:{\"id\":\"t-1\"}\n\n")
				<-ctx.Done()
			},
			end: EndProtocol, errCode: output.CodeProtocol,
		},
		"model-edit task with the largest selection": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				write(w, taskEvent("IN_PROGRESS"))
				write(w, largestSelectionEvent())
				<-ctx.Done()
			},
			end: EndTerminal, lastStatus: "SUCCEEDED",
		},
		"task event over the size limit": {
			script: func(ctx context.Context, w *io.PipeWriter) {
				// A literal, not DefaultMaxEventBytes: the data alone is
				// the 16 MiB bound, over it once its line ending counts.
				write(w, paddedTaskEvent(16<<20))
				<-ctx.Done()
			},
			end: EndProtocol, errCode: output.CodeProtocol,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var seen []string
				opts := defaultFollow
				opts.OnTask = func(task *Task) error { seen = append(seen, task.Status); return nil }
				res, err := Follow(t.Context(), pipeOpen("text/event-stream", c.script), opts)
				if err != nil {
					t.Fatal(err)
				}
				if res.End != c.end {
					t.Errorf("end = %s (%v), want %s", res.End, res.Err, c.end)
				}
				if got := time.Since(start); got != c.after {
					t.Errorf("ended after %v, want %v", got, c.after)
				}
				var last string
				if res.Task != nil {
					last = res.Task.Status
				}
				if last != c.lastStatus || res.Events != len(seen) {
					t.Errorf("last status %q, %d events (OnTask saw %v); want %q", last, res.Events, seen, c.lastStatus)
				}
				var code output.Code
				if res.Err != nil {
					code = res.Err.Code
				}
				if code != c.errCode {
					t.Errorf("error = %v, want code %q", res.Err, c.errCode)
				}
			})
		})
	}
}

func TestFollowErrorEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		open := pipeOpen("text/event-stream; charset=utf-8", func(ctx context.Context, w *io.PipeWriter) {
			write(w, taskEvent("IN_PROGRESS"))
			write(w, "event:error\ndata:{\"type\":\"not_found\",\"code\":\"task_not_found\",\"message\":\"Task not found\",\"doc_url\":null,\"status_code\":404}\n\n")
			<-ctx.Done()
		})
		var gotStatus int
		var gotBody string
		mapped := &output.Error{Code: output.CodeNotFound, HTTPStatus: 404, Message: "mapped"}
		opts := defaultFollow
		opts.ErrorEvent = func(status int, body []byte) *output.Error {
			gotStatus, gotBody = status, string(body)
			return mapped
		}
		res, err := Follow(t.Context(), open, opts)
		if err != nil {
			t.Fatal(err)
		}
		if res.End != EndError || res.Err != mapped {
			t.Fatalf("result = %+v, want the mapped error", res)
		}
		if gotStatus != 404 || !strings.Contains(gotBody, `"code":"task_not_found"`) {
			t.Errorf("ErrorEvent got (%d, %s), want 404 and the event data", gotStatus, gotBody)
		}
		if res.Task == nil || res.Task.Status != "IN_PROGRESS" {
			t.Errorf("last task = %v, want IN_PROGRESS kept", res.Task)
		}

		// Data that is not JSON is no error body: a protocol failure, and
		// the mapper is not asked.
		for _, data := range []string{"oops", "null", "[]"} {
			gotStatus = -1
			bad := pipeOpen("text/event-stream", func(ctx context.Context, w *io.PipeWriter) {
				write(w, "event:error\ndata:"+data+"\n\n")
				<-ctx.Done()
			})
			res, _ = Follow(t.Context(), bad, opts)
			if res.End != EndError || res.Err == nil || res.Err.Code != output.CodeProtocol || gotStatus != -1 {
				t.Errorf("error event data %q = %+v (mapper saw status %d), want a protocol error", data, res, gotStatus)
			}
		}
	})
}

func TestFollowSkipsUnknownEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		open := pipeOpen("text/event-stream", func(ctx context.Context, w *io.PipeWriter) {
			write(w, "event:progress\ndata:{}\n\n")
			write(w, taskEvent("SUCCEEDED"))
			<-ctx.Done()
		})
		var unknown []string
		opts := defaultFollow
		opts.OnUnknownEvent = func(name string) { unknown = append(unknown, name) }
		res, err := Follow(t.Context(), open, opts)
		if err != nil || res.End != EndTerminal || !slices.Equal(unknown, []string{"progress"}) {
			t.Errorf("Follow = %+v, %v; unknown events %v", res, err, unknown)
		}
	})
}

func TestFollowRefusesOtherContentTypes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		open := pipeOpen("application/json", func(ctx context.Context, w *io.PipeWriter) {
			write(w, `{"id":"t-1","status":"SUCCEEDED"}`)
		})
		res, err := Follow(t.Context(), open, defaultFollow)
		if err != nil || res.End != EndProtocol || res.Err.Code != output.CodeProtocol {
			t.Errorf("Follow = %+v, %v; want a protocol end", res, err)
		}
	})
}

func TestFollowInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(5*time.Second, cancel)
		open := pipeOpen("text/event-stream", func(ctx context.Context, w *io.PipeWriter) {
			write(w, taskEvent("IN_PROGRESS"))
			every(ctx, w, time.Second, ": keep-alive\n")
		})
		start := time.Now()
		res, err := Follow(ctx, open, defaultFollow)
		if err != nil || res.End != EndInterrupted || time.Since(start) != 5*time.Second {
			t.Errorf("Follow = %+v, %v after %v; want interrupted at 5s", res, err, time.Since(start))
		}
	})
}

func TestFollowOpenFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unauthorized := &output.Error{Code: output.CodeAuth, HTTPStatus: 401, Message: "HTTP 401"}
		res, err := Follow(t.Context(), func(context.Context) (*http.Response, error) { return nil, unauthorized }, defaultFollow)
		if !errors.Is(err, unauthorized) || res.End != "" {
			t.Errorf("Follow = %+v, %v; want the open error returned", res, err)
		}

		// A connection that never answers is cut by the idle timeout.
		start := time.Now()
		hang := func(ctx context.Context) (*http.Response, error) {
			<-ctx.Done()
			return nil, &output.Error{Code: output.CodeNetwork, Message: "dial: " + ctx.Err().Error()}
		}
		res, err = Follow(t.Context(), hang, defaultFollow)
		if err != nil || res.End != EndIdleTimeout || time.Since(start) != 15*time.Second {
			t.Errorf("Follow = %+v, %v after %v; want an idle timeout at 15s", res, err, time.Since(start))
		}
	})
}

func TestFollowOnTaskError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		open := pipeOpen("text/event-stream", func(ctx context.Context, w *io.PipeWriter) {
			write(w, taskEvent("IN_PROGRESS"))
			<-ctx.Done()
		})
		broken := errors.New("stdout closed")
		opts := defaultFollow
		opts.OnTask = func(*Task) error { return broken }
		if _, err := Follow(t.Context(), open, opts); !errors.Is(err, broken) {
			t.Errorf("Follow error = %v, want the OnTask error", err)
		}
	})
}

// Over a real connection, net/http must abort a blocked body read when the
// idle timer cancels the request; the pipe tests above assume it does.
func TestFollowIdleTimeoutOverHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, taskEvent("IN_PROGRESS"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	open := func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return nil, err
		}
		return srv.Client().Do(req)
	}
	res, err := Follow(t.Context(), open, FollowOptions{Timeout: time.Minute, IdleTimeout: 100 * time.Millisecond})
	if err != nil || res.End != EndIdleTimeout || res.Task == nil || res.Task.Status != "IN_PROGRESS" {
		t.Errorf("Follow = %+v, %v; want an idle timeout after the IN_PROGRESS event", res, err)
	}
}
