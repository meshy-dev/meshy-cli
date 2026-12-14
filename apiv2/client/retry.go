package client

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Retry policy: at most MaxAttempts tries; between them the server's
// Retry-After when it sends one, up to MaxRetryAfter (a longer wait ends the
// retries), and backoff otherwise.
const (
	MaxAttempts   = 3
	MaxRetryAfter = 30 * time.Second
)

// backoff is the wait before attempt n+1 when the server named none.
var backoff = func(n int) time.Duration { return time.Duration(n) * time.Second }

// Attempt is a try that failed and is followed by another.
type Attempt struct {
	// N is the try's number, from 1.
	N int
	// Response is what it got, or nil when it got none.
	Response *Response
	// Err is why it got none.
	Err error
	// Wait is how long before the next try.
	Wait time.Duration
}

// RetryOptions are the hooks of Retry; each may be nil.
type RetryOptions struct {
	// OnRetry is called for each try that is followed by another, before
	// the wait.
	OnRetry func(Attempt)
	// Sleep waits between tries; nil waits on a timer, or until ctx ends.
	Sleep func(context.Context, time.Duration) error
}

// Retry calls send, which sends one call that is safe to repeat, and tries
// again after a 429, a 5xx or a *SendError (but not one ctx's cancelling
// caused), up to MaxAttempts tries in all. It returns the last response or
// error; when ctx ends during a wait, it returns the wait's error.
func Retry(ctx context.Context, send func() (*Response, error), o RetryOptions) (*Response, error) {
	for n := 1; ; n++ {
		resp, err := send()
		wait, again := retryAfterFailure(resp, err, n)
		if !again || n == MaxAttempts {
			return resp, err
		}
		if o.OnRetry != nil {
			o.OnRetry(Attempt{N: n, Response: resp, Err: err, Wait: wait})
		}
		sleep := o.Sleep
		if sleep == nil {
			sleep = sleepCtx
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// Get sends a GET with Retry.
func (c *Client) Get(ctx context.Context, token string, call Call, o RetryOptions) (*Response, error) {
	return Retry(ctx, func() (*Response, error) { return c.Do(ctx, token, call) }, o)
}

// retryAfterFailure says whether a call that ended this way is tried
// again, and after how long.
func retryAfterFailure(resp *Response, err error, n int) (time.Duration, bool) {
	if err != nil {
		var se *SendError
		return backoff(n), errors.As(err, &se) && !errors.Is(err, context.Canceled)
	}
	if resp.Status != http.StatusTooManyRequests && resp.Status < 500 {
		return 0, false
	}
	if d, ok := RetryAfter(resp.Header); ok {
		return d, d <= MaxRetryAfter
	}
	return backoff(n), true
}

// RetryAfter reads a Retry-After header in seconds or as an HTTP date.
func RetryAfter(h http.Header) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0), true
	}
	return 0, false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
