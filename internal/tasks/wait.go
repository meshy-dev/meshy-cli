package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Fetch gets the task once. ctx bounds the whole request, headers and body;
// a read timeout of the fetch's own is a network failure (an *output.Error
// with code network). retryAfter is the response's Retry-After (on a task
// read, a 429 or a 503), zero when it sent none.
type Fetch func(ctx context.Context) (body []byte, retryAfter time.Duration, err error)

// WaitOptions configure Wait.
type WaitOptions struct {
	// Timeout is the budget. Zero means exactly one query.
	Timeout time.Duration
	// Interval is the first pause between polls when the server sends no
	// Retry-After; it grows 1.5 times per poll up to maxInterval.
	Interval time.Duration
	// OnTask is called with each task read.
	OnTask func(*Task)
}

// WaitResult is how a wait ended. Task is the last task read, nil when none
// was read in time.
type WaitResult struct {
	Task *Task
	// TimedOut is set when the budget ran out before a final status.
	TimedOut bool
	// Interrupted is set when ctx was canceled.
	Interrupted bool
	// Polls counts the task reads; FailedPolls the status requests that
	// failed transiently and were retried at the next poll.
	Polls       int
	FailedPolls int
	// LastPollError is the last of those failures.
	LastPollError error
}

const (
	minInterval = 250 * time.Millisecond
	maxInterval = 20 * time.Second
)

// Wait polls until the task reaches a final status, the budget runs out or
// ctx is canceled.
//
// Between polls it sleeps the server's Retry-After when it sent one, and the
// growing interval otherwise. A status request that fails with a 429, a 5xx,
// a read timeout or a dropped connection says nothing about the task, so it
// is retried at the next poll; any other failure (401, 404, a body that is not
// a task) ends the wait and is returned with the result so far.
//
// The deadline is monotonic and binds everything: each request is bounded by
// what is left of the budget, a sleep never passes it, and no request starts
// after it. A response read at or after the deadline is a timeout, never a
// late success or failure. With a zero Timeout, Wait reads the task once,
// bounded only by the fetch's own timeout, and returns whatever status it
// saw.
func Wait(ctx context.Context, fetch Fetch, opts WaitOptions) (WaitResult, error) {
	var res WaitResult
	single := opts.Timeout <= 0
	// time.Now carries the monotonic clock, so the deadline does not move
	// with the wall clock.
	deadline := time.Now().Add(opts.Timeout)
	interval := max(opts.Interval, minInterval)
	capInterval := max(interval, maxInterval)

	// pause sleeps until the next poll and reports whether to poll again.
	pause := func(hint time.Duration) bool {
		left := time.Until(deadline)
		if left <= 0 {
			res.TimedOut = true
			return false
		}
		d := interval
		if hint > 0 {
			d = hint
		}
		sleep(ctx, min(d, left))
		if ctx.Err() != nil {
			res.Interrupted = true
			return false
		}
		interval = min(capInterval, interval*3/2)
		return true
	}

	for {
		if ctx.Err() != nil {
			res.Interrupted = true
			return res, nil
		}
		remaining := time.Until(deadline)
		if !single && remaining <= 0 {
			res.TimedOut = true
			return res, nil
		}

		// A request the budget cuts off is the deadline.
		reqCtx, cancel := ctx, context.CancelFunc(func() {})
		if !single {
			reqCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		body, hint, err := fetch(reqCtx)
		// The request's timer can fire late, so the clock decides too: an
		// answer read at or after the deadline is a timeout (an
		// interruption after a Ctrl-C), whatever it says.
		cut := !single && (errors.Is(reqCtx.Err(), context.DeadlineExceeded) || !time.Now().Before(deadline))
		cancel()
		if cut {
			if ctx.Err() != nil {
				res.Interrupted = true
			} else {
				res.TimedOut = true
			}
			return res, nil
		}

		var task *Task
		if err == nil {
			if task, err = ParseTask(body); err != nil {
				err = &output.Error{Code: output.CodeProtocol, Message: "the task read returned " + err.Error(), Err: err}
			}
		}
		if err != nil {
			switch {
			case ctx.Err() != nil:
				res.Interrupted = true
				return res, nil
			case single || !transient(err):
				return res, err
			}
			res.FailedPolls++
			res.LastPollError = err
			if !pause(hint) {
				return res, nil
			}
			continue
		}

		res.Polls++
		res.Task = task
		if opts.OnTask != nil {
			opts.OnTask(task)
		}
		if task.Terminal() {
			return res, nil
		}
		if single {
			res.TimedOut = true
			return res, nil
		}
		if !pause(hint) {
			return res, nil
		}
	}
}

// transient reports whether a failed status request says nothing about the
// task: a 429, a 5xx, or a network failure with no response.
func transient(err error) bool {
	e, ok := errors.AsType[*output.Error](err)
	if !ok {
		return false
	}
	if e.HTTPStatus == 0 {
		return e.Code == output.CodeNetwork
	}
	return e.HTTPStatus == 429 || e.HTTPStatus >= 500
}

// sleep waits for d or until ctx is canceled.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
