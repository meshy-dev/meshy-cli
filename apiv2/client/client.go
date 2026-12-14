// Package client sends calls to the Meshy API v2 over HTTP and reads what
// comes back: the response, the v2 error body, and whether a create made a
// task.
//
// A Client sends a call once. It sends it over the http.RoundTripper it is
// given, so a caller can send through a proxy, a test server or a handler
// in the same process; it has no transport of its own. The credential and
// the User-Agent are the caller's: a Client keeps neither. A redirect is
// answered, never followed, so the credential never goes to another URL. A
// response body is read whole, up to MaxBodyBytes. Which calls may be sent
// again is the caller's to decide; Retry sends a call that is safe to
// repeat, such as a GET, again after a 429, a 5xx or no response.
package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultMaxBodyBytes is the largest response body a Client reads when
// MaxBodyBytes is zero. A larger 2xx body is an error; a refusal's body is
// cut at the limit, since its status stands.
const DefaultMaxBodyBytes = 16 << 20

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

// Response is a response and its body: all of it, but for a refusal (not
// a 2xx) whose body broke off or passed the limit, which keeps what came
// up to the limit.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// SendError is a request that got no response, or a 2xx response whose
// body broke off or passed the limit.
type SendError struct {
	// Sent is true once the whole request may have been written: from then
	// on the server may have acted on it. False means it cannot have, which
	// only an *http.Transport can show (see Client.Transport).
	Sent bool
	Err  error
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// Client sends calls to the v2 API. Its fields are read when it first
// sends, and must not change after.
type Client struct {
	// BaseURL is the v2 API base without a trailing slash, such as
	// https://api.meshy.ai/openapi/v2. A call's path is joined to it.
	BaseURL string
	// Resolve, when set, gives the absolute URL of a call in place of
	// BaseURL and its path: a caller that also sends to paths outside /v2/
	// says where they go.
	Resolve func(Call) (string, error)
	// Transport sends the requests. It must be set: a Client without one
	// sends nothing, and each request fails as not sent. Whether a request
	// that got no response was written is known only for an
	// *http.Transport, which reports it through httptrace. With any other
	// transport (a wrapper, a handler in the same process) such a request
	// counts as sent (SendError.Sent), since nothing shows it was not.
	Transport http.RoundTripper
	// UserAgent is the User-Agent of a request to url; nil sends Go's.
	UserAgent func(url string) string
	// Timeout bounds one request, its response body included; zero is no
	// bound beyond the context's.
	Timeout time.Duration
	// MaxBodyBytes caps a response body; zero is DefaultMaxBodyBytes. A
	// larger 2xx body is an error; a refusal's body is cut at the cap.
	MaxBodyBytes int
	// DescribeError, when set, turns the error of a request that got no
	// response, or whose body broke off, into the one its SendError
	// carries. Nil is Describe.
	DescribeError func(error) error
	// OnSend, when set, is called before each request goes out.
	OnSend func()
	// Log gets a debug record of each request; nil logs nothing.
	Log *slog.Logger

	once sync.Once
	http *http.Client
}

// HTTPClient is the http.Client the Client sends with: its Transport, and
// redirects answered rather than followed. A caller that needs a request
// shape Do does not make (a stream it reads as it comes) sends with it.
func (c *Client) HTTPClient() *http.Client {
	c.once.Do(func() {
		t := c.Transport
		if t == nil {
			t = noTransport{}
		}
		c.http = &http.Client{
			Transport: t,
			// A redirect is answered, never followed: the credential must
			// not go to another URL.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return c.http
}

// noTransport is the transport of a Client that was given none.
type noTransport struct{}

func (noTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the client has no Transport")
}

// URL is the absolute URL of a call: Resolve's, or BaseURL with the part
// of the path after /v2/, and the query.
func (c *Client) URL(call Call) (string, error) {
	if c.Resolve != nil {
		return c.Resolve(call)
	}
	rest, ok := strings.CutPrefix(call.Path, "/v2/")
	if !ok {
		return "", fmt.Errorf("API path %q does not start with /v2/", call.Path)
	}
	u := strings.TrimRight(c.BaseURL, "/") + "/" + rest
	if len(call.Query) > 0 {
		u += "?" + call.Query.Encode()
	}
	return u, nil
}

func (c *Client) log() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

// Do sends a call once with token as its bearer credential. A response of
// any status comes back as a *Response. A request that got none, or a 2xx
// whose body could not be read whole, fails with a *SendError, which wraps
// ctx's error when ctx ended; a call whose URL cannot be made fails with
// that error, nothing sent.
func (c *Client) Do(ctx context.Context, token string, call Call) (*Response, error) {
	target, err := c.URL(call)
	if err != nil {
		return nil, err
	}
	attempt := ctx
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		attempt, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	// written is whether the last attempt the transport made wrote the
	// whole request. The transport may retry a request on a fresh
	// connection only when it wrote nothing of it.
	var written atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) { written.Store(i.Err == nil) },
	}
	var body io.Reader
	if call.Body != nil {
		body = bytes.NewReader(call.Body)
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(attempt, trace), call.Method, target, body)
	if err != nil {
		return nil, err
	}
	// Without GetBody the transport cannot resend a body it has started to
	// write; it may still resend a request it wrote nothing of.
	req.GetBody = nil
	for k, vs := range call.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if c.UserAgent != nil {
		req.Header.Set("User-Agent", c.UserAgent(target))
	}
	req.Header.Set("Accept", "application/json")
	if call.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if c.OnSend != nil {
		c.OnSend()
	}
	start := time.Now()
	resp, err := c.HTTPClient().Do(req)
	if err != nil {
		c.log().Debug("http", "method", call.Method, "url", target, "error", err, "written", written.Load())
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			err = c.describe(err)
		}
		return nil, &SendError{Sent: written.Load() || !c.reportsWrites(), Err: err}
	}
	defer resp.Body.Close()
	limit := c.MaxBodyBytes
	if limit <= 0 {
		limit = DefaultMaxBodyBytes
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	c.log().Debug("http", "method", call.Method, "url", target, "status", resp.StatusCode, "ms", time.Since(start).Milliseconds())
	if err != nil && ctx.Err() != nil {
		// The context ended while the body was arriving: an
		// interruption, whatever the status line said.
		return nil, &SendError{Sent: true, Err: ctx.Err()}
	}
	if (err != nil || len(b) > limit) && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		// The status line and headers arrived: a refusal (and its
		// Retry-After) stands even when its body broke off or ran long.
		c.log().Debug("http", "method", call.Method, "url", target, "body_error", err, "body_bytes", len(b))
		return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b[:min(len(b), limit)]}, nil
	}
	if err != nil {
		return nil, &SendError{Sent: true, Err: fmt.Errorf("reading the %d response: %w", resp.StatusCode, c.describe(err))}
	}
	if len(b) > limit {
		return nil, &SendError{Sent: true, Err: fmt.Errorf("the %d response body exceeds %d bytes", resp.StatusCode, limit)}
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// reportsWrites is whether a request that got no response and was not
// reported written can be known not to have been sent: no transport is set
// (nothing is sent), or it is an *http.Transport, whose httptrace hooks
// report what it wrote. A trace hook another transport calls may come from
// a request it makes of its own.
func (c *Client) reportsWrites() bool {
	if c.Transport == nil {
		return true
	}
	_, std := c.Transport.(*http.Transport)
	return std
}

func (c *Client) describe(err error) error {
	if c.DescribeError != nil {
		return c.DescribeError(err)
	}
	return Describe(err, c.Timeout)
}

// Describe says what went wrong with a request in words: the URL is dropped
// (the caller names the call), a timeout names the limit, and a connection
// that closed says so.
func Describe(err error, timeout time.Duration) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		if timeout > 0 {
			return fmt.Errorf("no response within %s: %w", timeout, err)
		}
		return fmt.Errorf("no response in time: %w", err)
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("the connection closed before a response arrived: %w", err)
	}
	return err
}
