package exec

import (
	"context"
	"io"
	"net/http"

	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// Open sends a GET whose answer is a Server-Sent Events stream and returns
// the 2xx response with its body unread; the caller reads and closes it.
// Unlike Do it sets no read timeout: how long the stream stays open is up
// to ctx. A response of another status is read and returned as its
// ResponseError; no response at all is a network failure, or ctx's error
// when ctx ended. A 401 is answered as Do answers it: sent again once with
// a login another process refreshed meanwhile.
func (x *Executor) Open(ctx context.Context, cred credential.Credential, c Call) (*http.Response, error) {
	cred = x.current(cred)
	resp, err := x.open(ctx, cred, c)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		if next, ok := x.renew(ctx, cred); ok {
			resp.Body.Close()
			x.Log.Debug("http 401: the stored login was refreshed by another process; opening again with its token", "method", c.Method, "path", c.Path)
			cred = next
			resp, err = x.open(ctx, cred, c)
		}
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, x.ResponseError(c, &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, cred, SpecRoute)
	}
	x.answer(cred, resp.StatusCode)
	return resp, nil
}

// open sends the stream's GET once and returns the response, of any status,
// with its body unread.
func (x *Executor) open(ctx context.Context, cred credential.Credential, c Call) (*http.Response, error) {
	target, err := x.URL(c)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, target, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range c.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+cred.Secret)
	req.Header.Set("User-Agent", version.APIUserAgent(x.Getenv, target))
	req.Header.Set("Accept", "text/event-stream")

	if x.OnSend != nil {
		x.OnSend()
	}
	resp, err := x.api().HTTPClient().Do(req)
	if err != nil {
		x.Log.Debug("http", "method", c.Method, "url", target, "error", err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pe := proxy.Failure(err); pe != nil {
			err = pe
		}
		return nil, SendFailure(c, err)
	}
	x.Log.Debug("http", "method", c.Method, "url", target, "status", resp.StatusCode)
	return resp, nil
}
