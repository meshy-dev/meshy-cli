package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// maxBodyBytes caps a response body. A larger body is an error, never a
// truncation.
const maxBodyBytes = 16 << 20

// Call is one HTTP request to the v2 API.
type Call struct {
	Method string
	// Path is the API path with its parameters filled in, as the reference
	// writes it: /v2/tasks/0193…. It is joined to the base URL, which ends
	// in /v2.
	Path   string
	Query  url.Values
	Header http.Header
	// Body is the JSON request body; nil sends none.
	Body []byte
}

// Response is a response whose body has been read in full.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// SendError is a request that got no response.
type SendError struct {
	// Sent is true once the whole request has been written: from then on
	// the server may have acted on it. False means it cannot have.
	Sent bool
	Err  error
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// URL is the absolute URL of a call. A /v2/ path is under the v2 API base;
// a /creative-lab/ path is beside it, since Creative Lab has no v2
// (.../openapi/v2 → .../openapi/creative-lab/...).
func (x *Executor) URL(c Call) (string, error) {
	base, err := x.BaseURL()
	if err != nil {
		return "", err
	}
	var u string
	if rest, ok := strings.CutPrefix(c.Path, "/v2/"); ok {
		u = base + "/" + rest
	} else if strings.HasPrefix(c.Path, "/creative-lab/") {
		root, ok := strings.CutSuffix(base, "/v2")
		if !ok {
			return "", fmt.Errorf("the API base %s does not end in /v2, so where its Creative Lab API is is not known", base)
		}
		u = root + c.Path
	} else {
		return "", fmt.Errorf("API path %q does not start with /v2/ or /creative-lab/", c.Path)
	}
	if len(c.Query) > 0 {
		u += "?" + c.Query.Encode()
	}
	return u, nil
}

// Do sends a call once. A response of any status comes back as a
// *Response; a request that got none fails with a *SendError, which wraps
// ctx's error when ctx ended.
//
// The one exception, as in the 0.x releases: an OAuth login answered with
// a 401 is looked up again, and when another process has refreshed it
// since this run read it, the call is sent again once with the new token,
// which the rest of the run then uses. The v2 API authenticates a request
// before it acts on it, so a 401 means nothing was done and sending it
// again does not repeat a side effect.
func (x *Executor) Do(ctx context.Context, cred credential.Credential, c Call) (*Response, error) {
	cred = x.current(cred)
	resp, err := x.send(ctx, cred, c)
	if err != nil || resp.Status != http.StatusUnauthorized {
		if err == nil {
			x.answer(cred, resp.Status)
		}
		return resp, err
	}
	next, ok := x.renew(ctx, cred)
	if !ok {
		return resp, nil
	}
	x.Log.Debug("http 401: the stored login was refreshed by another process; sending again with its token", "method", c.Method, "path", c.Path)
	resp, err = x.send(ctx, next, c)
	if err == nil {
		x.answer(next, resp.Status)
	}
	return resp, err
}

// renew is the credential that replaces cred after a 401, when the
// credential source has one (credential.Renewer); later calls of the run
// then use it.
func (x *Executor) renew(ctx context.Context, cred credential.Credential) (credential.Credential, bool) {
	r, ok := x.Credentials.(credential.Renewer)
	if !ok || cred.Kind != credential.OAuth {
		return cred, false
	}
	next, ok := r.Renew(ctx, cred)
	if !ok || next.Secret == "" || next.Secret == cred.Secret {
		return cred, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.renewed == nil {
		x.renewed = map[string]credential.Credential{}
	}
	x.renewed[cred.Secret] = next
	return next, true
}

// current is the credential that replaced cred after a 401, or cred.
func (x *Executor) current(cred credential.Credential) credential.Credential {
	x.mu.Lock()
	defer x.mu.Unlock()
	for range len(x.renewed) {
		next, ok := x.renewed[cred.Secret]
		if !ok {
			break
		}
		cred = next
	}
	return cred
}

// send sends a call once.
func (x *Executor) send(ctx context.Context, cred credential.Credential, c Call) (*Response, error) {
	target, err := x.URL(c)
	if err != nil {
		return nil, err
	}
	_, read := timeouts(x.Getenv)
	attempt, cancel := context.WithTimeout(ctx, read)
	defer cancel()

	// written is whether the last attempt the transport made wrote the
	// whole request. The transport may retry a request on a fresh
	// connection only when it wrote nothing of it.
	var written atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) { written.Store(i.Err == nil) },
	}
	var body io.Reader
	if c.Body != nil {
		body = bytes.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(attempt, trace), c.Method, target, body)
	if err != nil {
		return nil, err
	}
	// Without GetBody the transport cannot resend a body it has started to
	// write; it may still resend a request it wrote nothing of.
	req.GetBody = nil
	for k, vs := range c.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+cred.Secret)
	req.Header.Set("User-Agent", version.APIUserAgent(x.Getenv, target))
	req.Header.Set("Accept", "application/json")
	if c.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if x.OnSend != nil {
		x.OnSend()
	}
	start := time.Now()
	resp, err := x.httpClient().Do(req)
	if err != nil {
		x.Log.Debug("http", "method", c.Method, "url", target, "error", err, "written", written.Load())
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			err = describeSendError(err, read)
		}
		return nil, &SendError{Sent: written.Load(), Err: err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	x.Log.Debug("http", "method", c.Method, "url", target, "status", resp.StatusCode, "ms", time.Since(start).Milliseconds())
	if err != nil && ctx.Err() != nil {
		// Ctrl-C while the body was arriving: an interruption, whatever
		// the status line said.
		return nil, &SendError{Sent: true, Err: ctx.Err()}
	}
	if (err != nil || len(b) > maxBodyBytes) && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		// The status line and headers arrived: a refusal (and its
		// Retry-After) stands even when its body broke off or ran long.
		x.Log.Debug("http", "method", c.Method, "url", target, "body_error", err, "body_bytes", len(b))
		return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b[:min(len(b), maxBodyBytes)]}, nil
	}
	if err != nil {
		return nil, &SendError{Sent: true, Err: fmt.Errorf("reading the %d response: %w", resp.StatusCode, describeSendError(err, read))}
	}
	if len(b) > maxBodyBytes {
		return nil, &SendError{Sent: true, Err: fmt.Errorf("the %d response body exceeds %d bytes", resp.StatusCode, maxBodyBytes)}
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// describeSendError says what went wrong in words: the URL is dropped (the
// caller names the call), a failure at the proxy says so, a timeout names
// the limit that applied, and a closed connection says so.
func describeSendError(err error, read time.Duration) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	var ne net.Error
	switch pe := proxy.Failure(err); {
	case pe != nil:
		return pe
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return fmt.Errorf("no response within %s (%s): %w", read, ReadTimeoutEnv, err)
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("the connection closed before a response arrived: %w", err)
	}
	return err
}

func (x *Executor) httpClient() *http.Client {
	if x.client != nil {
		return x.client
	}
	connect, _ := timeouts(x.Getenv)
	transport := x.Transport
	if transport == nil {
		t := proxy.Transport(x.Getenv)
		t.DialContext = (&net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = connect
		transport = t
	}
	x.client = &http.Client{
		Transport: transport,
		// A redirect is answered, never followed: the credential must not
		// go to another URL.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return x.client
}

// GET retry policy: at most maxAttempts tries; between them the server's
// Retry-After when it sends one, up to maxRetryAfter (a longer wait ends
// the retries), and backoff otherwise.
const (
	maxAttempts   = 3
	maxRetryAfter = 30 * time.Second
)

// backoff is the wait before attempt n+1 when the server named none.
var backoff = func(n int) time.Duration { return time.Duration(n) * time.Second }

// Get sends a GET, trying again after a 429, a 5xx or no response at all,
// up to maxAttempts tries. It returns the last response or error, and a
// warning for each failed try that was followed by another.
func (x *Executor) Get(ctx context.Context, cred credential.Credential, c Call) (*Response, []output.Warning, error) {
	var warnings []output.Warning
	for n := 1; ; n++ {
		resp, err := x.Do(ctx, cred, c)
		wait, again := retryAfterFailure(resp, err, n)
		if !again || n == maxAttempts {
			return resp, warnings, err
		}
		what := ""
		if err != nil {
			what = err.Error()
		} else {
			what = fmt.Sprintf("HTTP %d", resp.Status)
		}
		warnings = append(warnings, output.Warning{
			Code:    "request_retried",
			Message: fmt.Sprintf("%s %s failed (%s); trying again in %s", c.Method, c.Path, what, wait),
		})
		if err := x.sleep(ctx, wait); err != nil {
			return nil, warnings, err
		}
	}
}

// retryAfterFailure says whether a GET that ended this way is tried again,
// and after how long.
func retryAfterFailure(resp *Response, err error, n int) (time.Duration, bool) {
	if err != nil {
		var se *SendError
		return backoff(n), errors.As(err, &se) && !isInterrupt(err)
	}
	if resp.Status != http.StatusTooManyRequests && resp.Status < 500 {
		return 0, false
	}
	if d, ok := RetryAfter(resp.Header); ok {
		return d, d <= maxRetryAfter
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

func (x *Executor) sleep(ctx context.Context, d time.Duration) error {
	if x.Sleep != nil {
		return x.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
