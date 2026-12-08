package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The wait tests run in a synctest bubble: time is fake and moves only when
// every goroutine is blocked, so the offsets below are exact.

// step is one scripted answer of the fake server.
type step struct {
	status string        // a task with this status; "" with body or err set
	body   string        // the raw body, instead of a task
	hint   time.Duration // Retry-After
	err    error
	hang   bool // never answer; the request ends when its context does
	// readTimeout: no answer, and the fetch gives up after this long with
	// a network error, unless its context ends first.
	readTimeout time.Duration
	// slow: the answer comes after this long even when the context ended
	// first, as a response read in full before its timer fired does.
	slow time.Duration
}

// call is what one request looked like: when it started (since the wait
// began) and how long its context allowed it.
type call struct {
	at, limit time.Duration
}

type fakeServer struct {
	start time.Time
	steps []step
	calls []call
}

func (s *fakeServer) fetch(ctx context.Context) ([]byte, time.Duration, error) {
	c := call{at: time.Since(s.start), limit: -1}
	if dl, ok := ctx.Deadline(); ok {
		c.limit = time.Until(dl)
	}
	s.calls = append(s.calls, c)
	if len(s.calls) > len(s.steps) {
		return nil, 0, fmt.Errorf("unscripted request %d", len(s.calls))
	}
	st := s.steps[len(s.calls)-1]
	if st.hang {
		<-ctx.Done()
		return nil, 0, &output.Error{Code: output.CodeNetwork, Message: "read: " + ctx.Err().Error(), Err: ctx.Err()}
	}
	if st.readTimeout > 0 {
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(st.readTimeout):
			return nil, 0, &output.Error{Code: output.CodeNetwork, Message: "no response within " + st.readTimeout.String()}
		}
	}
	time.Sleep(st.slow)
	if st.err != nil {
		return nil, st.hint, st.err
	}
	if st.status != "" {
		return []byte(`{"id":"t-1","type":"image-to-3d","status":"` + st.status + `","progress":50}`), st.hint, nil
	}
	return []byte(st.body), st.hint, nil
}

func (s *fakeServer) offsets() []time.Duration {
	var out []time.Duration
	for _, c := range s.calls {
		out = append(out, c.at)
	}
	return out
}

func newFake(steps ...step) *fakeServer { return &fakeServer{start: time.Now(), steps: steps} }

func httpError(status int) error {
	return &output.Error{Code: output.CodeForHTTPStatus(status), HTTPStatus: status, Message: fmt.Sprintf("HTTP %d", status)}
}

func TestWaitSleepsRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFake(
			step{status: "PENDING", hint: 15 * time.Second},
			step{status: "IN_PROGRESS", hint: 5 * time.Second},
			step{status: "IN_PROGRESS", hint: 2 * time.Second},
			step{status: "SUCCEEDED"},
		)
		var seen []string
		res, err := Wait(t.Context(), s.fetch, WaitOptions{
			Timeout: 10 * time.Minute, Interval: 5 * time.Second,
			OnTask: func(task *Task) { seen = append(seen, task.Status) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{0, 15 * time.Second, 20 * time.Second, 22 * time.Second}; !slices.Equal(s.offsets(), want) {
			t.Errorf("requests at %v, want %v", s.offsets(), want)
		}
		if want := []string{"PENDING", "IN_PROGRESS", "IN_PROGRESS", "SUCCEEDED"}; !slices.Equal(seen, want) {
			t.Errorf("OnTask saw %v, want %v", seen, want)
		}
		if res.Task.Status != "SUCCEEDED" || res.TimedOut || res.Interrupted || res.Polls != 4 || res.FailedPolls != 0 {
			t.Errorf("result = %+v", res)
		}
	})
}

func TestWaitBacksOffWithoutRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFake(
			step{status: "IN_PROGRESS"}, step{status: "IN_PROGRESS"}, step{status: "IN_PROGRESS"},
			step{status: "IN_PROGRESS"}, step{status: "IN_PROGRESS"}, step{status: "SUCCEEDED"},
		)
		if _, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 10 * time.Minute, Interval: 5 * time.Second}); err != nil {
			t.Fatal(err)
		}
		// Pauses of 5s, 7.5s, 11.25s, 16.875s, then the 20s cap.
		want := []time.Duration{0, 5 * time.Second, 12500 * time.Millisecond, 23750 * time.Millisecond, 40625 * time.Millisecond, 60625 * time.Millisecond}
		if !slices.Equal(s.offsets(), want) {
			t.Errorf("requests at %v, want %v", s.offsets(), want)
		}
	})
}

func TestWaitRetriesTransientFailures(t *testing.T) {
	cases := map[string]struct {
		fail      step
		retriedAt time.Duration
	}{
		"429 waits its Retry-After": {fail: step{err: httpError(429), hint: 30 * time.Second}, retriedAt: 30 * time.Second},
		// Without a Retry-After, the interval, which grew to 7.5s after the
		// first pause.
		"503":                {fail: step{err: httpError(503)}, retriedAt: 7500 * time.Millisecond},
		"500":                {fail: step{err: httpError(500)}, retriedAt: 7500 * time.Millisecond},
		"dropped connection": {fail: step{err: &output.Error{Code: output.CodeNetwork, Message: "connection reset"}}, retriedAt: 7500 * time.Millisecond},
		"read timeout of the fetch": {
			fail:      step{readTimeout: 10 * time.Second},
			retriedAt: 17500 * time.Millisecond, // the 10s request, then the 7.5s pause
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newFake(step{status: "IN_PROGRESS", hint: 5 * time.Second}, c.fail, step{status: "SUCCEEDED"})
				res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 10 * time.Minute, Interval: 5 * time.Second})
				if err != nil {
					t.Fatalf("Wait = %v, want the failure retried", err)
				}
				if got := s.offsets(); len(got) != 3 || got[2]-got[1] != c.retriedAt {
					t.Errorf("requests at %v, want the retry %v after the failure", got, c.retriedAt)
				}
				if res.Task.Status != "SUCCEEDED" || res.Polls != 2 || res.FailedPolls != 1 || res.LastPollError == nil {
					t.Errorf("result = %+v", res)
				}
			})
		})
	}
}

func TestWaitEndsOnFinalFailures(t *testing.T) {
	cases := map[string]step{
		"401":                {err: httpError(401)},
		"404":                {err: httpError(404)},
		"400":                {err: httpError(400)},
		"array body":         {body: `[]`},
		"object w/o status":  {body: `{"id":"t-1"}`},
		"empty status":       {body: `{"id":"t-1","status":""}`},
		"not JSON":           {body: `<html>bad gateway</html>`},
		"unclassified error": {err: errors.New("boom")},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newFake(step{status: "IN_PROGRESS", hint: 5 * time.Second}, fail)
				res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 10 * time.Minute, Interval: 5 * time.Second})
				if err == nil {
					t.Fatalf("Wait succeeded, want the failure returned")
				}
				if len(s.calls) != 2 {
					t.Errorf("%d requests, want 2 (no retry)", len(s.calls))
				}
				if res.Task == nil || res.Task.Status != "IN_PROGRESS" || res.Polls != 1 || res.FailedPolls != 0 {
					t.Errorf("result = %+v, want the last task kept", res)
				}
			})
		})
	}
}

func TestWaitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var steps []step
		for range 10 {
			steps = append(steps, step{status: "IN_PROGRESS", hint: 25 * time.Second})
		}
		s := newFake(steps...)
		res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: time.Minute, Interval: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		// The last pause is cut to the 10s left, and no request starts at
		// the deadline.
		if want := []time.Duration{0, 25 * time.Second, 50 * time.Second}; !slices.Equal(s.offsets(), want) {
			t.Errorf("requests at %v, want %v", s.offsets(), want)
		}
		if got := time.Since(s.start); got != time.Minute {
			t.Errorf("returned after %v, want exactly the 1m budget", got)
		}
		if !res.TimedOut || res.Task == nil || res.Task.Status != "IN_PROGRESS" {
			t.Errorf("result = %+v, want timed out with the last task", res)
		}
		// Each request may use only what is left of the budget.
		if want := []time.Duration{time.Minute, 35 * time.Second, 10 * time.Second}; !slices.Equal(limits(s), want) {
			t.Errorf("request limits %v, want %v", limits(s), want)
		}
	})
}

func limits(s *fakeServer) []time.Duration {
	var out []time.Duration
	for _, c := range s.calls {
		out = append(out, c.limit)
	}
	return out
}

func TestWaitRequestCutByTheDeadlineIsATimeout(t *testing.T) {
	cases := map[string]step{
		"server never answers": {hang: true},
		// The fetch's own read timeout would end it later than the budget.
		"read timeout past the budget": {readTimeout: 2 * time.Minute},
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newFake(answer)
				res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 30 * time.Second})
				if err != nil {
					t.Fatalf("Wait = %v, want a timeout result", err)
				}
				if !res.TimedOut || res.Task != nil || res.FailedPolls != 0 || len(s.calls) != 1 {
					t.Errorf("result = %+v after %d requests, want one request and a timeout with no task", res, len(s.calls))
				}
				if got := time.Since(s.start); got != 30*time.Second {
					t.Errorf("returned after %v, want 30s", got)
				}
			})
		})
	}
}

// The request's timer can fire late, so an answer may be read in full at
// or after the deadline. It is a timeout all the same: never a late
// success, and never a late failure in place of the timeout. The result
// keeps the last task read in time.
func TestWaitAnswerAtOrAfterTheDeadlineIsATimeout(t *testing.T) {
	cases := map[string]step{
		"SUCCEEDED after the deadline": {status: "SUCCEEDED", slow: 15 * time.Second},
		"SUCCEEDED at the deadline":    {status: "SUCCEEDED", slow: 10 * time.Second},
		"404 after the deadline":       {err: httpError(404), slow: 15 * time.Second},
		"404 at the deadline":          {err: httpError(404), slow: 10 * time.Second},
	}
	for name, late := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Read at 0s, again at 20s; the budget ends at 30s.
				s := newFake(step{status: "IN_PROGRESS", hint: 20 * time.Second}, late)
				var seen []string
				res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 30 * time.Second, OnTask: func(task *Task) {
					seen = append(seen, task.Status)
				}})
				if err != nil {
					t.Fatalf("Wait = %v, want a timeout result", err)
				}
				if !res.TimedOut || res.Task == nil || res.Task.Status != "IN_PROGRESS" || res.Polls != 1 || !slices.Equal(seen, []string{"IN_PROGRESS"}) {
					t.Errorf("result = %+v, tasks seen %v; want a timeout with the task read at 0s", res, seen)
				}
			})
		})
	}
}

// A Ctrl-C that came while a late answer was on its way is an
// interruption, as it is for a request that fails, not a timeout.
func TestWaitInterruptedBeforeALateAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(32*time.Second, cancel)
		s := newFake(step{status: "SUCCEEDED", slow: 35 * time.Second})
		res, err := Wait(ctx, s.fetch, WaitOptions{Timeout: 30 * time.Second})
		if err != nil || !res.Interrupted || res.TimedOut || res.Task != nil {
			t.Errorf("Wait = %+v, %v; want interrupted with no task", res, err)
		}
	})
}

func TestWaitSingleQuery(t *testing.T) {
	cases := map[string]struct {
		answer   step
		timedOut bool
		wantErr  bool
	}{
		"running task":    {answer: step{status: "IN_PROGRESS", hint: 5 * time.Second}, timedOut: true},
		"finished task":   {answer: step{status: "FAILED"}},
		"503 not retried": {answer: step{err: httpError(503)}, wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newFake(c.answer, step{status: "SUCCEEDED"})
				res, err := Wait(t.Context(), s.fetch, WaitOptions{Timeout: 0})
				if (err != nil) != c.wantErr || res.TimedOut != c.timedOut {
					t.Errorf("Wait = %+v, %v; want timed out %v, error %v", res, err, c.timedOut, c.wantErr)
				}
				// Bounded only by the fetch's own read timeout.
				if len(s.calls) != 1 || s.calls[0].limit != -1 {
					t.Errorf("calls = %+v, want one with no deadline of the wait's", s.calls)
				}
			})
		})
	}
}

func TestWaitInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s := newFake(step{status: "IN_PROGRESS", hint: 30 * time.Second}, step{status: "SUCCEEDED"})
		time.AfterFunc(10*time.Second, cancel)
		res, err := Wait(ctx, s.fetch, WaitOptions{Timeout: 10 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Interrupted || res.TimedOut || res.Task == nil || res.Task.Status != "IN_PROGRESS" || len(s.calls) != 1 {
			t.Errorf("result = %+v after %d requests", res, len(s.calls))
		}
		if got := time.Since(s.start); got != 10*time.Second {
			t.Errorf("returned after %v, want at the cancel (10s)", got)
		}
	})
}
