package exec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// maxBodyBytes caps a response body. A larger 2xx body is an error; a
// refusal's body is cut at the cap, since its status stands.
const maxBodyBytes = client.DefaultMaxBodyBytes

// Call is one HTTP request to the v2 API, Response a response and its body,
// and SendError a request that got no response or a 2xx whose body could
// not be read whole: apiv2/client's.
type (
	Call      = client.Call
	Response  = client.Response
	SendError = client.SendError
)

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
// *Response; a request that got none, or a 2xx whose body could not be read
// whole, fails with a *SendError, which wraps ctx's error when ctx ended.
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
	return x.api().Do(ctx, cred.Secret, c)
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

// api is the apiv2 client the run sends with: the transport (the proxy the
// environment names, with the connect timeout), the read timeout, the
// User-Agent, and how a failed request is described.
func (x *Executor) api() *client.Client {
	if x.apiClient != nil {
		return x.apiClient
	}
	connect, read := timeouts(x.Getenv)
	transport := x.Transport
	if transport == nil {
		t := proxy.Transport(x.Getenv)
		t.DialContext = (&net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = connect
		transport = t
	}
	x.apiClient = &client.Client{
		Resolve:       x.URL,
		Transport:     transport,
		UserAgent:     func(target string) string { return version.APIUserAgent(x.Getenv, target) },
		Timeout:       read,
		DescribeError: func(err error) error { return describeSendError(err, read) },
		OnSend: func() {
			if x.OnSend != nil {
				x.OnSend()
			}
		},
		Log: x.Log,
	}
	return x.apiClient
}

// Get sends a GET, trying again after a 429, a 5xx or no response at all,
// as apiv2/client.Retry does, each try as Do sends it. It returns the last
// response or error, and a warning for each failed try that was followed
// by another.
func (x *Executor) Get(ctx context.Context, cred credential.Credential, c Call) (*Response, []output.Warning, error) {
	var warnings []output.Warning
	resp, err := client.Retry(ctx, func() (*Response, error) { return x.Do(ctx, cred, c) }, client.RetryOptions{
		Sleep: x.sleep,
		OnRetry: func(a client.Attempt) {
			what := ""
			if a.Err != nil {
				what = a.Err.Error()
			} else {
				what = fmt.Sprintf("HTTP %d", a.Response.Status)
			}
			warnings = append(warnings, output.Warning{
				Code:    "request_retried",
				Message: fmt.Sprintf("%s %s failed (%s); trying again in %s", c.Method, c.Path, what, a.Wait),
			})
		},
	})
	return resp, warnings, err
}

// RetryAfter reads a Retry-After header in seconds or as an HTTP date.
func RetryAfter(h http.Header) (time.Duration, bool) { return client.RetryAfter(h) }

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
